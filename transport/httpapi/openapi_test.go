package httpapi

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/BlueSkyXN/Feishu-SuperSearch/ai/demo"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// 复用仓库 api-check 的 Ruby/Psych 读取 YAML，使用项目已有的 JSON Schema 校验器。
// 普通 Go 测试不强制安装 Ruby，make verify 会检查两者。
func TestHTTPMatchesOpenAPI(t *testing.T) {
	if _, err := exec.LookPath("ruby"); err != nil {
		t.Skip("OpenAPI 校验需要 Ruby")
	}
	yaml, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "ruby", "-EUTF-8", "-rpsych", "-rjson", "-e", "print JSON.generate(Psych.safe_load(STDIN.read))")
	cmd.Stdin = bytes.NewReader(yaml)
	doc, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	parse := func(raw []byte) any {
		t.Helper()
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	const id = "https://example.invalid/openapi.json"
	if err := compiler.AddResource(id, parse(doc)); err != nil {
		t.Fatal(err)
	}
	check := func(pointer string, value any) {
		t.Helper()
		schema, err := compiler.Compile(id + pointer)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(value); err != nil {
			t.Error(err)
		}
	}
	a := testApp(t)
	a.Answerer = demo.Answerer{}
	handler := New(a).Handler()
	var sid string
	call := func(path, body string) map[string]any {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		route, _, _ := strings.Cut(path, "?")
		key := "#/paths/" + strings.ReplaceAll(route, "/", "~1") + "/" + strings.ToLower(method)
		if body != "" {
			check(key+"/requestBody/content/application~1json/schema", parse([]byte(body)))
		}
		req := loopbackRequest(method, strings.ReplaceAll(path, "{id}", sid), strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, %.200s", path, w.Code, w.Body.String())
		}
		data := parse(w.Body.Bytes())
		check(key+"/responses/200/content/application~1json/schema", data)
		return data.(map[string]any)
	}

	call("/v1/health", "")
	call("/v1/capabilities", "")
	search := call("/v1/search", `{"query":"项目","sources":["docs","messages","meetings","tasks"],"limit_per_source":1,"budget":{"max_pages_per_source":1},"filters":{"completed":false}}`)
	sid = search["session_id"].(string)
	candidates := search["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatal("expected demo candidates")
	}
	cid := candidates[0].(map[string]any)["ref"].(map[string]any)["canonical_id"]
	call("/v1/search/continue", fmt.Sprintf(`{"session_id":%q,"sources":["tasks"]}`, sid))
	call("/v1/fetch", fmt.Sprintf(`{"session_id":%q,"items":[{"ref":{"canonical_id":%q},"projection":["content"]}]}`, sid, cid))
	call("/v1/sessions/{id}?view=compact", "")
	call("/v1/sessions/{id}", "")
	call("/v1/query", `{"source":"tasks","filter":{"completed":false}}`)
	call("/v1/query", `{"source":"tasks","filter":{"completed":true}}`)
	call("/v1/resolve", `{"text":"unmatched-offline-example","source":"people"}`)
	call("/v1/resolve", `{"text":"张三","source":"people"}`)
	call("/v1/expand", `{"ref":{"source":"docs","kind":"document","native_id":"dox_demo_plan"}}`)
	call("/v1/expand", `{"ref":{"source":"meetings","kind":"meeting","native_id":"m_demo_review"}}`)
	call("/v1/search", `{"query":"unmatched-offline-example","strategy":{"disable_source_quota":true}}`)
	call("/v1/research", `{"query":"unmatched-offline-example","sources":["docs"]}`)
	call("/v1/research", `{"query":"评审会","sources":["meetings","minutes"],"fetch_top_k":1,"fetch_related":1}`)
	call("/v1/research", `{"query":"评审会","sources":["meetings","minutes"],"deep":false}`)
	call("/v1/research", `{"query":"评审会","sources":["meetings","minutes"],"fetch_top_k":1,"fetch_related":1,"budget":{"max_fetches":1}}`)
	call("/v1/ask", `{"query":"讨论群","sources":["messages","docs"],"fetch_top_k":1,"fetch_related":1}`)
	call("/v1/search", `{"query":"unmatched-offline-example"}`)
	call("/v1/ask", `{"query":"unmatched-offline-example","sources":["docs"]}`)
	call("/v1/sessions?view=compact", "")
	call("/v1/sessions", "")
}
