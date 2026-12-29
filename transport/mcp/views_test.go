package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/BlueSkyXN/Feishu-SuperSearch/adapter/larkcli"
	appcore "github.com/BlueSkyXN/Feishu-SuperSearch/internal/app"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/engine"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/research"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
	"github.com/BlueSkyXN/Feishu-SuperSearch/provider"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func mockServer(t *testing.T, answer bool) *Server {
	t.Helper()
	cfg := appcore.DefaultConfig()
	cfg.Backend, cfg.Storage.Type = "mock", "memory"
	cfg.AI.Enabled, cfg.AI.Answer.Enabled, cfg.AI.Provider = answer, answer, "demo"
	a, err := appcore.Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return New(a)
}

func checkSchema(t *testing.T, def schema, value any) {
	t.Helper()
	asJSON := func(input any) any {
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		return obj
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	const id = "https://example.test/tool.json"
	if err := c.AddResource(id, asJSON(def)); err != nil {
		t.Fatal(err)
	}
	compiled, err := c.Compile(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := compiled.Validate(asJSON(value)); err != nil {
		t.Fatalf("MCP response or request violates schema: %v", err)
	}
}

func TestToolSchemasCoverCallsViewsAndErrors(t *testing.T) {
	s := mockServer(t, true)
	tools := map[string]tool{}
	for _, info := range s.tools() {
		if info.OutputSchema == nil || info.Annotations["readOnlyHint"] != true {
			t.Fatalf("incomplete tool %s", info.Name)
		}
		tools[info.Name] = info
	}
	seen := map[string]bool{}
	call := func(name string, args schema) schema {
		t.Helper()
		name = "feishu_" + name
		seen[name] = true
		checkSchema(t, tools[name].InputSchema, args)
		params, _ := json.Marshal(schema{"name": name, "arguments": args})
		v, err := s.handle(t.Context(), request{JSONRPC: "2.0", Method: "tools/call", Params: params})
		if err != nil {
			t.Fatalf("%s: %+v", name, err)
		}
		res := v.(map[string]any)
		if res["isError"] != false {
			t.Fatalf("%s returned %v", name, res["structuredContent"])
		}
		checkSchema(t, tools[name].OutputSchema, res["structuredContent"])
		encoded, _ := json.Marshal(res["structuredContent"])
		var structured, text schema
		if err := json.Unmarshal(encoded, &structured); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(res["content"].([]map[string]any)[0]["text"].(string)), &text); err != nil || !reflect.DeepEqual(text, structured) {
			t.Fatalf("%s content differs: %v", name, err)
		}
		if args["view"] == "compact" {
			data := structured
			if name == "feishu_ask" {
				data = structured["research"].(map[string]any)
			}
			if data["budget"] == nil {
				t.Fatalf("%s lost budget", name)
			}
		}
		return structured
	}
	call("capabilities", schema{})
	call("resolve", schema{"text": "张三"})
	call("search", schema{"query": "no-such-term-12345"})
	snap := call("search", schema{"query": "A 项目", "view": "compact", "sources": []string{"docs", "meetings"}})
	sid := snap["session_id"]
	refs := map[string]schema{}
	for _, v := range snap["candidates"].([]any) {
		ref := v.(map[string]any)["ref"].(map[string]any)
		refs[ref["source"].(string)] = schema{"canonical_id": ref["canonical_id"]}
	}
	call("fetch", schema{"session_id": sid, "items": []schema{{"ref": refs["docs"], "projection": []string{"content"}}}})
	for _, mode := range []string{"compact", "full", "debug"} {
		batch := call("fetch", schema{"session_id": sid, "view": mode, "items": []schema{{"ref": refs["docs"], "projection": []string{"content"}}}})
		item := batch["items"].([]any)[0].(map[string]any)
		if item["cached"] != true || item["artifact"].(map[string]any)["chunks"] == nil || batch["budget"] == nil {
			t.Fatalf("%s lost cached document or budget: %+v", mode, batch)
		}
	}
	call("expand", schema{"session_id": sid, "ref": refs["meetings"], "max_depth": 1})
	call("continue", schema{"session_id": sid, "view": "compact"})
	call("query", schema{"source": "tasks", "filter": schema{"query": "测试", "completed": false}, "view": "compact"})
	compact := call("get_session", schema{"session_id": sid, "view": "compact"})
	if _, ok := compact["events"]; ok || len(compact["artifacts"].([]any)) != 1 {
		t.Fatal("compact session should retain the index and omit events")
	}
	full := call("get_session", schema{"session_id": sid})
	if full["events"] == nil || len(full["artifacts"].([]any)) != 1 {
		t.Fatal("rendering changed stored session")
	}
	for _, mode := range []string{"compact", "full", "debug"} {
		r := call("research", schema{"query": "A 项目", "view": mode})
		if (mode == "debug") != (r["plan_result"] != nil) || (mode != "compact") != (r["artifact_pack"] != nil) {
			t.Fatalf("invalid %s result", mode)
		}
		a := call("ask", schema{"query": "A 项目", "view": mode})
		answer := a["answer"].(map[string]any)
		if len(answer["citations"].([]any)) == 0 || a["research"].(map[string]any)["evidence_pack"] == nil {
			t.Fatal("missing citations or evidence")
		}
	}
	for _, name := range []string{"research", "ask"} {
		b := call(name, schema{"query": "评审会", "sources": []string{"meetings", "minutes"}, "fetch_top_k": 1, "fetch_related": 1, "view": "compact"})
		answer := b["answer"]
		if name == "ask" {
			b = b["research"].(map[string]any)
		}
		reads, ok := b["related_reads"].([]any)
		if !ok || len(reads) != 1 || reads[0].(map[string]any)["relation"] != "meeting.has_minute" {
			t.Fatalf("missing related read in %s: %v", name, reads)
		}
		toID := reads[0].(map[string]any)["to_id"]
		linkedEvidence := ""
		for _, item := range b["evidence_pack"].(map[string]any)["evidence"].([]any) {
			ev := item.(map[string]any)
			if ev["source_ref"].(map[string]any)["canonical_id"] == toID && strings.Contains(ev["quote"].(string), "最终决策由张三确认") {
				linkedEvidence = ev["id"].(string)
			}
		}
		if linkedEvidence == "" {
			t.Fatal("cannot trace linked meeting decision")
		}
		if name == "ask" {
			cited := false
			for _, c := range answer.(map[string]any)["citations"].([]any) {
				if c.(map[string]any)["evidence_id"] == linkedEvidence {
					cited = true
				}
			}
			if !cited {
				t.Fatal("linked decision not cited")
			}
		}
	}
	if len(seen) != 10 || len(tools) != 10 {
		t.Fatalf("seen %d of %d", len(seen), len(tools))
	}
	for _, tc := range []struct{ name, args string }{{"research", `{"query":"x","view":"wrong"}`}, {"fetch", `{"items":[]}`}, {"get_session", `{"session_id":"missing"}`}} {
		params, _ := json.Marshal(toolCall{Name: "feishu_" + tc.name, Arguments: json.RawMessage(tc.args)})
		v, _ := s.handle(t.Context(), request{JSONRPC: "2.0", Method: "tools/call", Params: params})
		res := v.(map[string]any)
		if res["isError"] != true {
			t.Errorf("invalid %s call succeeded", tc.name)
		}
		checkSchema(t, tools["feishu_"+tc.name].OutputSchema, res["structuredContent"])
	}
}

func TestResearchDepthAndCompactEvidence(t *testing.T) {
	s := mockServer(t, false)
	run := func(args string) any {
		t.Helper()
		v, err := s.callTool(t.Context(), toolCall{Name: "feishu_research", Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	deep := run(`{"query":"A 项目"}`).(research.Result)
	shallow := run(`{"query":"A 项目","deep":false}`).(research.Result)
	if len(deep.EvidencePack.Evidence) == 0 || len(shallow.Plan.Nodes) != 1 || len(shallow.ArtifactPack.Artifacts) != 0 || len(shallow.EvidencePack.Evidence) != 0 || shallow.PlanResult.Budget.FetchesUsed != 0 {
		t.Fatalf("unexpected depth: deep=%d shallow=%+v", len(deep.EvidencePack.Evidence), shallow)
	}
	short := run(`{"query":"A 项目","deep":false,"view":"compact"}`).(resultView)
	if len(short["candidates"].([]map[string]any)) == 0 {
		t.Fatal("shallow view lost candidates")
	}
	deep.Warnings = []string{"one source failed"}
	deep.PlanResult.Partial = true
	deep.PlanResult.Nodes["failed"] = kernel.NodeResult{Error: kernel.NewError(kernel.ErrMissingScope, "scope")}
	mini := view("compact").research(deep)
	if mini["errors"] == nil || mini["partial"] != true || !reflect.DeepEqual(mini["warnings"], deep.Warnings) || !reflect.DeepEqual(mini["evidence_pack"], deep.EvidencePack) || !reflect.DeepEqual(mini["sources"], deep.CandidatePack.Sources) {
		t.Fatal("compact view dropped evidence or coverage information")
	}
	before, _ := json.Marshal(toolResult(deep, false))
	after, _ := json.Marshal(toolResult(mini, false))
	if len(after)*2 >= len(before) || strings.Contains(string(after), `"plan_result"`) || strings.Contains(string(after), `"artifact_pack"`) {
		t.Fatalf("compact view still contains detailed traces: %d vs %d bytes", len(after), len(before))
	}
}

type meetingRunner struct{ failures int }

func (r meetingRunner) Run(_ context.Context, spec larkcli.CommandSpec) (larkcli.CommandResult, error) {
	method := strings.Join(spec.Args[:2], " ")
	if method != "vc +search" && method != "vc +detail" {
		return larkcli.CommandResult{}, fmt.Errorf("unexpected command %v", spec.Args)
	}
	var meetings []map[string]string
	for i, id := range []string{"mt_ok", "mt_one", "mt_two"} {
		item := map[string]string{"meeting_id": id, "topic": "评审"}
		if method == "vc +detail" && i > 0 && i <= r.failures {
			item["error"] = "permission denied"
		}
		meetings = append(meetings, item)
	}
	data, err := json.Marshal(map[string]any{"ok": true, "data": map[string]any{"meetings": meetings}})
	return larkcli.CommandResult{Stdout: data}, err
}

func TestCompactResearchIdentifiesFailedMeetings(t *testing.T) {
	for n := 0; n <= 2; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			reg := provider.NewRegistry()
			for _, p := range larkcli.NewProviders(meetingRunner{failures: n}, larkcli.Config{}) {
				if err := reg.Register(p, true); err != nil {
					t.Fatal(err)
				}
			}
			e := engine.New(reg, nil, engine.Config{})
			defer e.Close()
			s := New(&appcore.App{Registry: reg, Engine: e})
			params := json.RawMessage(`{"name":"feishu_research","arguments":{"query":"评审","sources":["meetings"],"fetch_top_k":3,"view":"compact"}}`)
			v, rpcErr := s.handle(t.Context(), request{JSONRPC: "2.0", Method: "tools/call", Params: params})
			if rpcErr != nil || v.(map[string]any)["isError"] != false {
				t.Fatalf("response=%v err=%+v", v, rpcErr)
			}
			var out struct {
				Partial bool `json:"partial"`
				Errors  map[string]struct {
					Details struct {
						Items []kernel.ArtifactResult `json:"items"`
					} `json:"details"`
				} `json:"errors"`
			}
			if err := json.Unmarshal(v.(map[string]any)["structuredContent"].(json.RawMessage), &out); err != nil {
				t.Fatal(err)
			}
			items := out.Errors["fetch_top"].Details.Items
			if out.Partial != (n > 0) || len(items) != n {
				t.Fatalf("want %d object errors, got %+v", n, out)
			}
			for i, item := range items {
				if item.Ref.NativeID != []string{"mt_one", "mt_two"}[i] || item.Ref.CanonicalID == "" || item.Error == nil || item.Error.Type != kernel.ErrMissingScope || item.Artifact != nil {
					t.Fatalf("wrong object error: %+v", item)
				}
			}
		})
	}
}

func TestToolTextUsesSingleLineJSONWithoutEscapingXMLTags(t *testing.T) {
	xml := "<fragment><p>上线 & 回归</p></fragment>"
	payload := kernel.Artifact{Chunks: []kernel.ContentChunk{{Text: xml}}}
	for _, input := range []any{payload, resultView{"artifact": payload}} {
		result := toolResult(input, false)
		content := result["content"].([]map[string]any)[0]["text"].(string)
		if strings.Contains(content, "\n") || !strings.Contains(content, xml) || !json.Valid([]byte(content)) {
			t.Fatalf("excess formatting or invalid text: %s", content)
		}
	}
}

func TestInvalidToolValueKeepsResponseEncodable(t *testing.T) {
	v := toolResult(map[string]any{"bad": make(chan int)}, false)
	b, err := json.Marshal(v)
	if err != nil || v["isError"] != true || !bytes.Contains(b, []byte(`"type":"internal"`)) {
		t.Fatalf("result=%s err=%v", b, err)
	}
}

func TestCompactFetchKeepsNormalizedContentAndDoesNotEditCache(t *testing.T) {
	body := strings.Repeat("只保留一份正文", 240)
	doc := kernel.Artifact{Ref: kernel.ObjectRef{Kind: kernel.KindDocument}, Projection: kernel.ProjectionContent,
		Metadata: map[string]any{"document": map[string]any{"markdown": body, "reference_map": map[string]any{"page": "block_1"}}},
		Chunks:   []kernel.ContentChunk{{ID: "c", Text: body}}, Provenance: kernel.Provenance{Backend: "lark-cli"}}
	msg := kernel.Artifact{Ref: kernel.ObjectRef{Kind: kernel.KindMessage}, Projection: kernel.ProjectionContent | kernel.ProjectionContext,
		Metadata: map[string]any{"context": map[string]any{"chat_id": "chat"}, "items": []any{map[string]any{"sender": "owner", "body": map[string]any{"content": body}}}},
		Chunks:   []kernel.ContentChunk{{Text: body}}, Provenance: kernel.Provenance{Backend: "lark-cli"}}
	minute := kernel.Artifact{Ref: kernel.ObjectRef{Kind: kernel.KindMinute}, Projection: kernel.ProjectionSummary,
		Summary: &kernel.NativeSummary{Text: body}, Metadata: map[string]any{"detail": map[string]any{"title": "评审会议"}, "artifacts": map[string]any{"summary": body}},
		Provenance: kernel.Provenance{Backend: "openapi"}}
	other := kernel.Artifact{Ref: kernel.ObjectRef{Kind: kernel.KindTask}, Metadata: map[string]any{"content": "任务字段", "completed": false}, Provenance: kernel.Provenance{Backend: "lark-cli"}}
	noText := kernel.Artifact{Ref: kernel.ObjectRef{Kind: kernel.KindMessage}, Metadata: map[string]any{"body": map[string]any{"content": "仅有原始消息"}}, Provenance: kernel.Provenance{Backend: "openapi"}}
	batch := kernel.ArtifactBatch{SessionID: "rs_test", Partial: true, Items: []kernel.ArtifactResult{
		{Artifact: &doc, Cached: true}, {Artifact: &msg, Shared: true}, {Artifact: &minute, Error: kernel.NewError(kernel.ErrVersionIncompatible, "没有逐字稿")}, {Artifact: &other}, {Artifact: &noText}, {Error: kernel.NewError(kernel.ErrMissingScope, "缺少权限")},
	}}
	raw, _ := json.Marshal(batch)
	v, err := view("compact").render(batch, nil)
	if err != nil {
		t.Fatal(err)
	}
	short, _ := json.Marshal(v)
	if bytes.Count(short, []byte(body)) != 3 || len(short)*3 >= len(raw)*2 {
		t.Fatalf("repeated provider payload: %d copies, %d vs %d bytes", bytes.Count(short, []byte(body)), len(short), len(raw))
	}
	for _, s := range []string{"block_1", "owner", "chat_id", "评审会议", "缺少权限", "没有逐字稿", "任务字段", "仅有原始消息", `"cached":true`, `"shared":true`, `"partial":true`} {
		if !bytes.Contains(short, []byte(s)) {
			t.Errorf("compact fetch missing %q", s)
		}
	}
	for _, mode := range []view{"", "debug", "full"} {
		full, err := mode.render(batch, nil)
		after, _ := json.Marshal(full)
		if err != nil || !bytes.Equal(raw, after) {
			t.Fatalf("%q changed original data", mode)
		}
	}
}
