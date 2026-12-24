package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BlueSkyXN/Feishu-SuperSearch/adapter/larkcli"
	"github.com/BlueSkyXN/Feishu-SuperSearch/adapter/replay"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/engine"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/research"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
	"github.com/BlueSkyXN/Feishu-SuperSearch/planner"
	"github.com/BlueSkyXN/Feishu-SuperSearch/provider"
)

type cliStub func(context.Context, larkcli.CommandSpec) (larkcli.CommandResult, error)

func (f cliStub) Run(ctx context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
	return f(ctx, s)
}

func cliResult(payload string) (larkcli.CommandResult, error) {
	return larkcli.CommandResult{Stdout: []byte(`{"ok":true,"data":` + payload + `}`)}, nil
}

func cliEngine(t *testing.T, runner cliStub) *engine.Engine {
	t.Helper()
	registry := provider.NewRegistry()
	for _, p := range larkcli.NewProviders(runner, larkcli.Config{}) {
		if err := registry.Register(p, true); err != nil {
			t.Fatal(err)
		}
	}
	e := engine.New(registry, nil, engine.Config{ProviderTimeout: time.Second})
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func TestScopedDocumentReadsAreIsolatedFromEachOtherAndFullText(t *testing.T) {
	var calls atomic.Int32
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		calls.Add(1)
		if idx := slices.Index(s.Args, "--keyword"); idx >= 0 {
			return cliResult(fmt.Sprintf(`{"document":{"content":"<fragment mode=\"keyword\">%s</fragment>"}}`, s.Args[idx+1]))
		}
		return cliResult(`{"document":{"markdown":"FULL"}}`)
	})
	ref := kernel.ObjectRef{Source: kernel.SourceDocs, Kind: kernel.KindDocument, NativeID: "dox_test"}
	full := kernel.FetchRequest{Ref: ref, Projection: kernel.ProjectionContent}
	subset := func(term string) kernel.FetchRequest {
		return kernel.FetchRequest{Ref: ref, Projection: kernel.ProjectionContent, Document: &kernel.DocumentSelection{Scope: "keyword", Keyword: term}}
	}
	fetch := func(sid string, items ...kernel.FetchRequest) kernel.ArtifactBatch {
		t.Helper()
		batch, err := e.Fetch(t.Context(), kernel.FetchBatchRequest{SessionID: sid, Items: items})
		if err != nil || batch.Partial {
			t.Fatalf("fetch=%+v err=%v", batch, err)
		}
		return batch
	}
	first := fetch("", subset("first"), subset("second"), subset("first"))
	if len(first.Items) != 2 || calls.Load() != 2 || !strings.Contains(first.Items[0].Artifact.Chunks[0].Text, "first") || !strings.Contains(first.Items[1].Artifact.Chunks[0].Text, "second") {
		t.Fatalf("distinct scopes coalesced or reordered: %+v", first)
	}
	sid := first.SessionID
	snap, err := e.Session(t.Context(), sid, kernel.Identity{})
	if err != nil || len(snap.Artifacts) != 0 || len(snap.Candidates) != 1 {
		t.Fatalf("session=%+v err=%v", snap, err)
	}
	second := fetch(sid, full)
	if second.Items[0].Cached || second.Items[0].Artifact.Chunks[0].Text != "FULL" {
		t.Fatalf("fragment treated as full text: %+v", second)
	}
	mixed := fetch(sid, subset("third"), full)
	if !mixed.Items[1].Cached || mixed.Items[0].Cached || len(mixed.Items[0].Artifact.Chunks) != 1 || !strings.Contains(mixed.Items[0].Artifact.Chunks[0].Text, "third") || calls.Load() != 4 {
		t.Fatalf("full text escaped into subset: %+v", mixed)
	}
	snap, err = e.Session(t.Context(), sid, kernel.Identity{})
	if err != nil || len(snap.Artifacts) != 1 || snap.Artifacts[0].Document != nil || len(snap.Artifacts[0].Chunks) != 1 || snap.Artifacts[0].Chunks[0].Text != "FULL" {
		t.Fatalf("scope overwrote cache: %+v %v", snap.Artifacts, err)
	}
}

func TestBatchBudgetAndReplayPreserveObjectErrors(t *testing.T) {
	var calls atomic.Int32
	runner := cliStub(func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		calls.Add(1)
		if !strings.Contains(strings.Join(s.Args, " "), "vc +detail --meeting-ids a,b,c ") {
			return larkcli.CommandResult{}, fmt.Errorf("unexpected args %v", s.Args)
		}
		return cliResult(`{"meetings":[{"meeting_id":"b","error":"missing scope"},{"meeting_id":"c","topic":"C"},{"meeting_id":"a","topic":"A"}]}`)
	})
	store, err := replay.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var base kernel.Provider
	for _, p := range larkcli.NewProviders(runner, larkcli.Config{}) {
		if p.Descriptor().Source == kernel.SourceMeetings {
			base = p
		}
	}
	recording, err := replay.Wrap(base, store)
	if err != nil {
		t.Fatal(err)
	}
	var items []kernel.FetchRequest
	for _, id := range []string{"a", "b", "c", "d"} {
		items = append(items, kernel.FetchRequest{Ref: kernel.ObjectRef{Source: kernel.SourceMeetings, Kind: kernel.KindMeeting, NativeID: id}, Projection: kernel.ProjectionContent})
	}
	for _, p := range []kernel.Provider{recording, replay.NewProvider(base.Descriptor(), store)} {
		reg := provider.NewRegistry()
		if err := reg.Register(p, true); err != nil {
			t.Fatal(err)
		}
		e := engine.New(reg, nil, engine.Config{})
		batch, err := e.Fetch(t.Context(), kernel.FetchBatchRequest{Items: items, Budget: kernel.SearchBudget{MaxFetches: 3, MaxCalls: 1}})
		_ = e.Close()
		if err != nil || !batch.Partial || len(batch.Items) != 4 || batch.Budget.CallsUsed != 1 || batch.Budget.FetchesUsed != 3 || calls.Load() != 1 {
			t.Fatalf("backend=%s calls=%d batch=%+v err=%v", p.Descriptor().Backend, calls.Load(), batch, err)
		}
		if batch.Items[0].Artifact == nil || batch.Items[0].Artifact.Chunks[0].Text != "A" || batch.Items[2].Artifact == nil || batch.Items[2].Artifact.Chunks[0].Text != "C" ||
			batch.Items[1].Error == nil || batch.Items[1].Error.Type != kernel.ErrMissingScope || batch.Items[3].Error == nil || batch.Items[3].Error.Type != kernel.ErrBudgetExhausted {
			t.Fatalf("incorrect per-object results: %+v", batch.Items)
		}
	}
}

func TestMinutesGroupOnlyMatchingProjections(t *testing.T) {
	var mu sync.Mutex
	var commands []string
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		mu.Lock()
		commands = append(commands, strings.Join(s.Args, " "))
		mu.Unlock()
		ids := strings.Split(s.Args[slices.Index(s.Args, "--minute-tokens")+1], ",")
		var rows []map[string]any
		for _, id := range ids {
			rows = append(rows, map[string]any{"minute_token": id, "artifacts": map[string]any{"summary": "摘要", "keywords": []string{"项目"}}})
		}
		data, _ := json.Marshal(map[string]any{"minutes": rows})
		return cliResult(string(data))
	})
	var items []kernel.FetchRequest
	for i, projection := range []kernel.ProjectionSet{kernel.ProjectionSummary, kernel.ProjectionStructure, kernel.ProjectionSummary, kernel.ProjectionStructure} {
		items = append(items, kernel.FetchRequest{Ref: kernel.ObjectRef{Kind: kernel.KindMinute, Source: kernel.SourceMinutes, NativeID: fmt.Sprintf("m%d", i)}, Projection: projection})
	}
	b, err := e.Fetch(t.Context(), kernel.FetchBatchRequest{Items: items})
	if err != nil || b.Partial || b.Budget.CallsUsed != 2 || len(commands) != 2 {
		t.Fatalf("calls=%v, batch=%+v, err=%v", commands, b, err)
	}
	got := strings.Join(commands, "\n")
	if !strings.Contains(got, "m0,m2 --summary --todo") || !strings.Contains(got, "m1,m3 --chapter --keyword") {
		t.Fatalf("mixed projection groups: %q", got)
	}
}

func TestHistoryQueryDoesNotChangeSearchPagingOrCrossIdentity(t *testing.T) {
	var historyCalls atomic.Int32
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		switch s.Args[1] {
		case "+messages-search":
			if slices.Contains(s.Args, "next-search") {
				return cliResult(`{"messages":[{"message_id":"om_second","content":"新命中"}]}`)
			}
			return cliResult(`{"messages":[{"message_id":"om_hit","chat_id":"oc_test","content":"原始命中"}],"has_more":true,"page_token":"next-search"}`)
		case "+chat-messages-list":
			historyCalls.Add(1)
			return cliResult(`{"messages":[{"message_id":"om_before","content":"计划明天上线"}],"has_more":true,"page_token":"next-history"}`)
		}
		return larkcli.CommandResult{}, fmt.Errorf("unexpected command %v", s.Args)
	})
	s, err := e.Search(t.Context(), kernel.SearchRequest{Query: "命中", Sources: []kernel.SourceID{kernel.SourceMessages}, Strategy: kernel.SearchStrategy{Pagination: "none"}, Filters: kernel.SearchFilters{PersonIDs: []string{"ou_person"}, ChatIDs: []string{"oc_test"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := kernel.QueryRequest{SessionID: s.SessionID, Source: kernel.SourceMessages, Container: &kernel.ObjectRef{Kind: kernel.KindChat, NativeID: "oc_test"}}
	q, err := e.Query(t.Context(), req)
	if err != nil || q.Continuation == nil || q.Continuation.Cursor != "next-history" || len(q.Candidates) != 1 || q.Candidates[0].Snippet != "计划明天上线" {
		t.Fatalf("query=%+v err=%v", q, err)
	}
	req.Container.ScopeKey = "other"
	if _, err := e.Query(t.Context(), req); err == nil || kernel.DetailFromError(err).Type != kernel.ErrIdentityRequired || historyCalls.Load() != 1 {
		t.Fatalf("identity check failed: %v", err)
	}
	next, err := e.Continue(t.Context(), kernel.ContinueRequest{SessionID: s.SessionID})
	if err != nil || len(next.Candidates) != 2 || next.Sources[0].Filters == nil || !slices.Equal(next.Sources[0].Filters.Ignored, []string{"person_ids"}) || !slices.Equal(next.Sources[0].Filters.Applied, []string{"chat_ids"}) {
		t.Fatalf("continue=%+v err=%v", next, err)
	}
	for _, c := range next.Candidates {
		if c.Ref.NativeID == "om_before" {
			t.Fatal("history leaked into search results")
		}
	}
}

func TestResearchKeepsMessageBodyWhenChatMetadataIsAbsent(t *testing.T) {
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		switch s.Args[0] {
		case "im":
			return cliResult(`{"messages":[{"message_id":"om_decision","content":"改期"}]}`)
		case "api":
			return cliResult(`{"items":[{"message_id":"om_decision","msg_type":"text","body":{"content":"{\"text\":\"评审决定改到周四\"}"}}]}`)
		default:
			return larkcli.CommandResult{}, fmt.Errorf("unexpected command %v", s.Args)
		}
	})
	r, err := (research.Service{Kernel: e}).Run(t.Context(), research.Request{UserRequest: planner.UserRequest{Query: "评审", Sources: []kernel.SourceID{kernel.SourceMessages}, Deep: true}})
	if err != nil || len(r.EvidencePack.Evidence) != 1 || r.EvidencePack.Evidence[0].Quote != "评审决定改到周四" || len(r.ArtifactPack.Artifacts) != 1 || r.ArtifactPack.Artifacts[0].Projection.Has(kernel.ProjectionContext) {
		t.Fatalf("body lost or context invented: evidence=%v artifacts=%d partial=%v err=%v", r.EvidencePack.Evidence, len(r.ArtifactPack.Artifacts), r.PlanResult.Partial, err)
	}
}

func TestFetchCoalescesSessionAliasesBeforeBatching(t *testing.T) {
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		if s.Args[0] == "im" {
			return cliResult(`{"messages":[{"message_id":"om_a","chat_id":"oc_test","content":"测试"}]}`)
		}
		if s.Args[2] != "/open-apis/im/v1/messages/om_a" {
			return larkcli.CommandResult{}, fmt.Errorf("duplicate request sent to batch endpoint: %v", s.Args)
		}
		return cliResult(`{"items":[{"message_id":"om_a","chat_id":"oc_test","body":{"content":"测试"}}]}`)
	})
	s, err := e.Search(t.Context(), kernel.SearchRequest{Query: "测试", Sources: []kernel.SourceID{kernel.SourceMessages}})
	if err != nil || len(s.Candidates) != 1 {
		t.Fatalf("search=%+v err=%v", s, err)
	}
	ref := s.Candidates[0].Ref
	b, err := e.Fetch(t.Context(), kernel.FetchBatchRequest{SessionID: s.SessionID, Items: []kernel.FetchRequest{
		{Ref: kernel.ObjectRef{CanonicalID: ref.CanonicalID}, Projection: kernel.ProjectionContent},
		{Ref: kernel.ObjectRef{NativeID: ref.NativeID, Kind: ref.Kind, Source: ref.Source}, Projection: kernel.ProjectionRelations},
	}})
	if err != nil || b.Partial || len(b.Items) != 1 || b.Budget.FetchesUsed != 1 || b.Items[0].Artifact == nil || !b.Items[0].Artifact.Projection.Has(kernel.ProjectionContent|kernel.ProjectionRelations) {
		t.Fatalf("aliases were not combined: %+v err=%v", b, err)
	}
	foreign := ref
	foreign.ScopeKey = "other"
	b, err = e.Fetch(t.Context(), kernel.FetchBatchRequest{SessionID: s.SessionID, Items: []kernel.FetchRequest{
		{Ref: foreign, Projection: kernel.ProjectionContent},
		{Ref: ref, Projection: kernel.ProjectionContent},
	}})
	if err != nil || !b.Partial || len(b.Items) != 2 || b.Items[0].Error == nil || b.Items[0].Error.Type != kernel.ErrIdentityRequired || !b.Items[1].Cached {
		t.Fatalf("invalid alias mixed with valid cached result: %+v err=%v", b, err)
	}
}

func TestRelatedResearchReadsOnlyEligibleLinksOnce(t *testing.T) {
	var mu sync.Mutex
	var docs []string
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		switch s.Args[0] {
		case "drive":
			return cliResult(`{"results":[]}`)
		case "im":
			return cliResult(`{"messages":[{"message_id":"om_one","content":"方案"},{"message_id":"om_two","content":"说明"}]}`)
		case "api":
			if s.Args[2] != "/open-apis/im/v1/messages/mget" {
				return larkcli.CommandResult{}, fmt.Errorf("unexpected expansion: %v", s.Args)
			}
			return cliResult(`{"items":[
				{"message_id":"om_two","chat_id":"oc_team","body":{"content":"外部链接 https://other.invalid/docx/wrong 表格 https://example.feishu.cn/sheets/s1 参考 https://example.feishu.cn/docx/second 及 https://example.feishu.cn/docx/third"}},
				{"message_id":"om_one","chat_id":"oc_team","msg_type":"post","body":{"content":"{\"title\":\"方案\",\"content\":[[{\"tag\":\"a\",\"text\":\"第一份计划\",\"href\":\"https://example.feishu.cn/docx/first\"},{\"tag\":\"a\",\"text\":\"相同对象\",\"href\":\"https://example.feishu.cn/docx/first#b\"}]]}"}}
			]}`)
		case "docs":
			url := s.Args[slices.Index(s.Args, "--doc")+1]
			mu.Lock()
			docs = append(docs, url)
			mu.Unlock()
			return cliResult(`{"document":{"content":"原文确认了责任人，另见 https://example.feishu.cn/docx/fourth"}}`)
		}
		return larkcli.CommandResult{}, fmt.Errorf("unexpected provider call: %v", s.Args)
	})
	r, err := (research.Service{Kernel: e}).Run(t.Context(), research.Request{UserRequest: planner.UserRequest{Query: "方案", Sources: []kernel.SourceID{kernel.SourceMessages, kernel.SourceDocs}, Deep: true, FetchTopK: 2, FetchRelated: 2}})
	slices.Sort(docs)
	if err != nil || r.PlanResult.Partial || !slices.Equal(docs, []string{"https://example.feishu.cn/docx/first", "https://example.feishu.cn/docx/second"}) || len(r.ArtifactPack.RelatedReads) != 2 || r.PlanResult.Budget.FetchesUsed != 4 || r.PlanResult.Budget.CallsUsed != 5 {
		t.Fatalf("docs=%v reads=%+v budget=%+v partial=%v err=%v", docs, r.ArtifactPack.RelatedReads, r.PlanResult.Budget, r.PlanResult.Partial, err)
	}
	for _, read := range r.ArtifactPack.RelatedReads {
		found := false
		for _, ev := range r.EvidencePack.Evidence {
			if ev.SourceRef.CanonicalID == read.ToID && strings.Contains(ev.Quote, "确认了责任人") {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing evidence for %s", read.ToID)
		}
	}
}

func TestRelatedResearchBatchesMinuteSummariesAndPreservesFailures(t *testing.T) {
	var calls atomic.Int32
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		switch strings.Join(s.Args[:2], " ") {
		case "vc +search":
			return cliResult(`{"meetings":[{"meeting_id":"one","topic":"评审"},{"meeting_id":"two","topic":"会后"}]}`)
		case "vc +detail":
			return cliResult(`{"meetings":[{"meeting_id":"two","topic":"会后","minute_token":"obc_two"},{"meeting_id":"one","topic":"评审","minute_token":"obc_one"}]}`)
		case "minutes +search":
			return cliResult(`{"minutes":[]}`)
		case "minutes +detail":
			calls.Add(1)
			if slices.Contains(s.Args, "--transcript") || !slices.Contains(s.Args, "--summary") || !slices.Contains(s.Args, "obc_one,obc_two") {
				return larkcli.CommandResult{}, fmt.Errorf("unexpected minute flags %v", s.Args)
			}
			return cliResult(`{"minutes":[{"minute_token":"obc_two","error":"permission denied"},{"minute_token":"obc_one","artifacts":{"summary":"决定推迟两天"}}]}`)
		}
		return larkcli.CommandResult{}, fmt.Errorf("extra call %v", s.Args)
	})
	r, err := (research.Service{Kernel: e}).Run(t.Context(), research.Request{UserRequest: planner.UserRequest{Query: "评审", Sources: []kernel.SourceID{kernel.SourceMeetings, kernel.SourceMinutes}, Deep: true, FetchTopK: 2, FetchRelated: 2}})
	reads := r.ArtifactPack.RelatedReads
	if err != nil || !r.PlanResult.Partial || calls.Load() != 1 || len(reads) != 2 || reads[0].Error != nil || reads[1].Error == nil || reads[1].Error.Type != kernel.ErrMissingScope || len(r.Warnings) == 0 || r.PlanResult.Budget.CallsUsed != 4 || r.PlanResult.Budget.FetchesUsed != 4 || len(r.EvidencePack.Evidence) != 3 || !strings.Contains(r.Summary, "决定推迟两天") {
		t.Fatalf("reads=%+v warnings=%v calls=%d budget=%+v evidence=%d err=%v", reads, r.Warnings, calls.Load(), r.PlanResult.Budget, len(r.EvidencePack.Evidence), err)
	}
}

func TestRelatedMinuteReusesSummaryWithoutReturningCachedTranscript(t *testing.T) {
	var reads atomic.Int32
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		switch strings.Join(s.Args[:2], " ") {
		case "vc +search":
			return cliResult(`{"meetings":[{"meeting_id":"one","topic":"评审"}]}`)
		case "vc +detail":
			return cliResult(`{"meetings":[{"meeting_id":"one","topic":"评审","minute_token":"obc_one"}]}`)
		case "minutes +search":
			return cliResult(`{"minutes":[]}`)
		case "minutes +detail":
			reads.Add(1)
			if s.Dir == "" || !slices.Contains(s.Args, "--transcript") {
				return larkcli.CommandResult{}, fmt.Errorf("unexpected transcript command: %v", s.Args)
			}
			if err := os.WriteFile(filepath.Join(s.Dir, "transcript.txt"), []byte("旧会话逐字稿"), 0600); err != nil {
				return larkcli.CommandResult{}, err
			}
			return cliResult(`{"minutes":[{"minute_token":"obc_one","artifacts":{"summary":"决定推迟两天","chapters":[{"title":"旧章节"}],"todos":[{"content":"跟进进度"}]}}]}`)
		}
		return larkcli.CommandResult{}, fmt.Errorf("unexpected call %v", s.Args)
	})
	ref := kernel.ObjectRef{Kind: kernel.KindMinute, Source: kernel.SourceMinutes, NativeID: "obc_one"}
	seed, err := e.Fetch(t.Context(), kernel.FetchBatchRequest{Items: []kernel.FetchRequest{{Ref: ref, Projection: kernel.ProjectionSummary | kernel.ProjectionStructure | kernel.ProjectionContent}}})
	if err != nil || seed.Partial || len(seed.Items) != 1 || len(seed.Items[0].Artifact.Chunks) < 2 {
		t.Fatalf("seed=%+v err=%v", seed, err)
	}
	r, err := (research.Service{Kernel: e, Planner: relationTestReusePlanner{seed.SessionID}}).Run(t.Context(), research.Request{UserRequest: planner.UserRequest{Query: "评审", Sources: []kernel.SourceID{kernel.SourceMeetings, kernel.SourceMinutes}, Deep: true, FetchTopK: 1, FetchRelated: 1}})
	if err != nil || r.PlanResult.Partial || len(r.ArtifactPack.RelatedReads) != 1 || !r.ArtifactPack.RelatedReads[0].Cached || reads.Load() != 1 || len(r.ArtifactPack.Artifacts) != 2 {
		t.Fatalf("reads=%+v err=%v", r.ArtifactPack.RelatedReads, err)
	}
	a := r.ArtifactPack.Artifacts[1]
	if a.Projection != kernel.ProjectionSummary || len(a.Chunks) != 0 || len(a.Metadata) != 0 || a.Provenance.RawRef != nil || a.Summary == nil || len(a.Summary.Chapters) != 0 || !strings.Contains(r.Summary, "跟进进度") || strings.Contains(r.Summary, "旧") {
		t.Fatalf("summary-only read returned extra content: projection=%v summary=%s", a.Projection, r.Summary)
	}
	cached, err := e.Fetch(t.Context(), kernel.FetchBatchRequest{SessionID: seed.SessionID, Items: []kernel.FetchRequest{{Ref: ref, Projection: kernel.ProjectionContent}}})
	if err != nil || !cached.Items[0].Cached || cached.Items[0].Artifact.Chunks[0].Text != "旧会话逐字稿" {
		t.Fatalf("scope reduction changed session: %+v err=%v", cached, err)
	}
}

func TestRelatedAllowanceCannotFundUnrelatedRerankReads(t *testing.T) {
	p := &workflowProvider{}
	e, _ := newWorkflowEngine(t, p, "memory")
	reranker := workflowReranker(func(_ context.Context, cs []kernel.Candidate) ([]kernel.Candidate, error) {
		out := slices.Clone(cs)
		out[0], out[1] = out[1], out[0]
		return out, nil
	})
	req := research.Request{UserRequest: planner.UserRequest{Query: "budget", Sources: []kernel.SourceID{kernel.SourceDocs}, Deep: true, FetchTopK: 1, FetchRelated: 2, Budget: kernel.SearchBudget{MaxPagesPerSource: 1}}}
	result, err := (research.Service{Kernel: e, Reranker: reranker}).Run(t.Context(), req)
	if err != nil || len(p.fetched) != 1 || result.PlanResult.Budget.FetchesUsed != 1 || len(result.ArtifactPack.RelatedReads) != 0 {
		t.Fatalf("unrelated rerank used link allowance: %v budget=%+v err=%v", p.fetched, result.PlanResult.Budget, err)
	}
}

func TestResearchKeepsAvailableMinuteEvidenceWithoutTranscript(t *testing.T) {
	var calls atomic.Int32
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		if s.Args[1] == "+search" {
			return cliResult(`{"minutes":[{"minute_token":"obc_one","title":"上线评审"}]}`)
		}
		calls.Add(1)
		return cliResult(`{"minutes":[{"minute_token":"obc_one","artifacts":{"summary":"确认周四上线","todos":[{"content":"完成回归","assignees":["张三"]}],"chapters":[],"keywords":[],"transcript_file":""}}]}`)
	})
	req := research.Request{UserRequest: planner.UserRequest{Query: "评审", Sources: []kernel.SourceID{kernel.SourceMinutes}, Deep: true, FetchTopK: 1}}
	r, err := (research.Service{Kernel: e}).Run(t.Context(), req)
	if err != nil || !r.PlanResult.Partial || len(r.ArtifactPack.Artifacts) != 1 || len(r.EvidencePack.Evidence) != 2 || !strings.Contains(r.Summary, "确认周四上线") || !strings.Contains(r.Summary, "完成回归") || len(r.Warnings) == 0 || calls.Load() != 1 {
		t.Fatalf("summary lost, calls=%d partial=%v warnings=%v evidence=%d err=%v", calls.Load(), r.PlanResult.Partial, r.Warnings, len(r.EvidencePack.Evidence), err)
	}
	a := r.ArtifactPack.Artifacts[0]
	if !a.Projection.Has(kernel.ProjectionSummary) || a.Projection.Any(kernel.ProjectionContent|kernel.ProjectionStructure) || len(a.Chunks) != 0 {
		t.Fatalf("fabricated transcript or chapters: %+v", a)
	}
	get := func(projection kernel.ProjectionSet) kernel.ArtifactResult {
		b, err := e.Fetch(t.Context(), kernel.FetchBatchRequest{SessionID: r.PlanResult.SessionID, Items: []kernel.FetchRequest{{Ref: a.Ref, Projection: projection}}})
		if err != nil || len(b.Items) != 1 {
			t.Fatalf("fetch: err=%v items=%d", err, len(b.Items))
		}
		return b.Items[0]
	}
	if got := get(kernel.ProjectionSummary); got.Error != nil || !got.Cached || calls.Load() != 1 {
		t.Fatalf("summary was not cached: %+v", got)
	}
	if got := get(kernel.ProjectionContent); got.Error == nil || got.Cached || got.Artifact != nil || calls.Load() != 2 {
		t.Fatalf("content-only fetch must fail: %+v", got)
	}
	if got := get(kernel.ProjectionSummary | kernel.ProjectionContent); got.Error == nil || got.Error.Subtype != "partial_projection" || got.Artifact == nil || got.Artifact.Summary.Text != "确认周四上线" || calls.Load() != 3 {
		t.Fatalf("retry dropped cached summary: %+v", got)
	}
}

func TestPartialMinuteBatchChargesBytesAndMergesSummaryWithChapters(t *testing.T) {
	e := cliEngine(t, func(_ context.Context, s larkcli.CommandSpec) (larkcli.CommandResult, error) {
		if !slices.Contains(s.Args, "--summary") {
			return cliResult(`{"minutes":[{"minute_token":"first","artifacts":{"chapters":[{"title":"结论","summary_content":"本周五复查"}]}}]}`)
		}
		return cliResult(`{"minutes":[{"minute_token":"second","artifacts":{"summary":"另一个摘要","chapters":[{"title":"开场"}]}},{"minute_token":"first","artifacts":{"summary":"原摘要","todos":[{"content":"验收"}]}}]}`)
	})
	want := kernel.ProjectionSummary | kernel.ProjectionStructure
	req := kernel.FetchBatchRequest{}
	for _, id := range []string{"first", "second"} {
		req.Items = append(req.Items, kernel.FetchRequest{Ref: kernel.ObjectRef{Source: kernel.SourceMinutes, Kind: kernel.KindMinute, NativeID: id}, Projection: want})
	}
	b, err := e.Fetch(t.Context(), req)
	if err != nil || !b.Partial || len(b.Items) != 2 || b.Budget.CallsUsed != 1 || b.Budget.BytesUsed == 0 || b.Items[0].Error == nil || b.Items[0].Error.Subtype != "partial_projection" || b.Items[0].Artifact == nil || b.Items[1].Error != nil || b.Items[1].Artifact == nil {
		t.Fatalf("batch did not distinguish partial and complete results: %+v, err=%v", b, err)
	}
	req.SessionID = b.SessionID
	b, err = e.Fetch(t.Context(), req)
	a := b.Items[0].Artifact
	if err != nil || b.Partial || !b.Items[1].Cached || a == nil || !a.Projection.Has(want) || a.Summary == nil || a.Summary.Text != "原摘要" || len(a.Summary.Todos) != 1 || len(a.Chunks) != 1 || a.Chunks[0].Text != "结论\n本周五复查" || a.Projection.Has(kernel.ProjectionContent) {
		t.Fatalf("incremental fetch lost summary or claimed transcript: %+v err=%v", a, err)
	}
	req.SessionID = ""
	req.Budget.MaxBytes = 1
	b, err = e.Fetch(t.Context(), req)
	if err != nil || len(b.Items) != 2 || b.Items[0].Artifact != nil || b.Items[0].Error == nil || b.Items[0].Error.Type != kernel.ErrBudgetExhausted {
		t.Fatalf("partial result bypassed byte budget: %+v, err=%v", b, err)
	}
}
