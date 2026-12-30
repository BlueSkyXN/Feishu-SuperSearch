package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/research"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/session"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func TestCLIResearchShallowAndFilterCoverage(t *testing.T) {
	t.Setenv("SFS_STORAGE_TYPE", "memory")
	exec := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if err := run(t.Context(), append([]string{"--backend", "mock"}, args...), &stdout, &stderr); err != nil {
			t.Fatalf("%v: %v %s", args, err, stderr.String())
		}
		return stdout.String()
	}
	var r research.Result
	if err := json.Unmarshal([]byte(exec("--output", "json", "research", "A 项目", "--deep=false")), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.CandidatePack.Candidates) == 0 || len(r.ArtifactPack.Artifacts) != 0 || r.PlanResult.Budget.FetchesUsed != 0 {
		t.Fatalf("unexpected shallow result: %+v", r)
	}
	if text := exec("research", "A 项目", "--deep=false", "--sources", "docs"); !strings.Contains(text, "A 项目上线计划") {
		t.Fatalf("missing candidates: %s", text)
	}
	var s kernel.SearchSnapshot
	if err := json.Unmarshal([]byte(exec("--output", "json", "search", "A 项目", "--sources", "docs", "--person-ids", "ou_a,ou_b", "--sender-ids", "ou_b", "--chat-ids", "oc_test", "--completed=false")), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Sources) != 1 || s.Sources[0].Filters == nil || !slices.Equal(s.Sources[0].Filters.Ignored, []string{"chat_ids", "completed", "person_ids", "sender_ids"}) {
		t.Fatalf("filter coverage: %+v", s.Sources)
	}
}

func TestWorkflowCLIShowsRelatedSourceAndAvailableEvidence(t *testing.T) {
	t.Setenv("SFS_STORAGE_TYPE", "memory")
	for _, command := range []string{"research", "ask"} {
		for _, limit := range []string{"1", "2"} {
			var out, ew bytes.Buffer
			err := run(t.Context(), []string{"--config", "../../config.demo.json", command, "评审会", "--sources", "meetings,minutes", "--fetch-top", "1", "--fetch-related", "1", "--max-fetches", limit}, &out, &ew)
			text := out.String()
			if err != nil || !strings.Contains(text, "A 项目上线评审会 → 妙记摘要") || !strings.Contains(text, "读取 "+limit+" 个对象") {
				t.Fatalf("%s: %v %s", command, err, text)
			}
			if limit == "2" {
				if !strings.Contains(text, "负责人：张三") || !strings.Contains(text, "3 条证据") || strings.Contains(text, "assignee=") {
					t.Fatalf("missing readable action items: %s", text)
				}
			} else if !strings.Contains(text, "未读到") || strings.Contains(text, "最终决策由张三确认") {
				t.Fatalf("partial result claimed a missing decision: %s", text)
			}
		}
	}
}

func TestWorkflowCLISharesSearchFiltersAndLimits(t *testing.T) {
	t.Setenv("SFS_STORAGE_TYPE", "memory")
	for _, command := range []string{"research", "ask"} {
		var w, ew bytes.Buffer
		err := run(t.Context(), []string{"--config", "../../config.demo.json", "--output", "json", command, "项目", "--sources", "tasks", "--person-ids", "ou_a,ou_b", "--completed=false", "--after", "2020-01-01", "--max-fetches", "1", "--max-calls", "4"}, &w, &ew)
		if err != nil {
			t.Fatalf("%s: %v %.100s", command, err, ew.String())
		}
		var result research.Result
		if command == "ask" {
			var body struct {
				Research research.Result `json:"research"`
			}
			if err := json.Unmarshal(w.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			result = body.Research
		} else if err := json.Unmarshal(w.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		var req kernel.SearchRequest
		if len(result.Plan.Nodes) == 0 || json.Unmarshal(result.Plan.Nodes[0].Request, &req) != nil || req.Filters.Completed == nil || *req.Filters.Completed || req.Filters.After == nil || !slices.Equal(req.Filters.PersonIDs, []string{"ou_a", "ou_b"}) || result.PlanResult.Budget.MaxCalls != 4 || result.PlanResult.Budget.FetchesUsed != 1 {
			t.Fatalf("%s filters=%+v budget=%+v", command, req.Filters, result.PlanResult.Budget)
		}
	}
}

func TestCLIMessageQueryKeepsContainerSelection(t *testing.T) {
	t.Setenv("SFS_STORAGE_TYPE", "memory")
	args := []string{"--backend", "mock", "--output", "json", "query", "--source", "messages", "--filter", `{"query":"项目"}`}
	for _, tc := range []struct {
		flags []string
		want  kernel.ErrorType
	}{
		{nil, ""},
		{[]string{"--container-kind", "chat"}, kernel.ErrInvalidRequest},
		{[]string{"--container-kind", "chat", "--container-id", ""}, kernel.ErrInvalidRequest},
		{[]string{"--container-kind=thread", "--container-id=  "}, kernel.ErrInvalidRequest},
		{[]string{"--container-id="}, kernel.ErrInvalidRequest},
		{[]string{"--container-kind", "chat", "--container-id", "oc_example"}, kernel.ErrUnsupported},
		{[]string{"--container-id", "feishu:other:chat:oc_example"}, kernel.ErrIdentityRequired},
	} {
		var out, ew bytes.Buffer
		err := run(t.Context(), append(args, tc.flags...), &out, &ew)
		if tc.want == "" {
			if err != nil || !strings.Contains(out.String(), "om_demo_delay") {
				t.Fatalf("keyword query failed: %v %s", err, out.String())
			}
		} else if err == nil || kernel.DetailFromError(err).Type != tc.want || out.Len() != 0 {
			t.Errorf("flags=%q: want %s and no results, got err=%v stdout=%d bytes", tc.flags, tc.want, err, out.Len())
		}
	}
}

func TestCLIQueryPrintsStatusAndCursorWithoutQueryText(t *testing.T) {
	t.Setenv("SFS_STORAGE_TYPE", "memory")
	var w, ew bytes.Buffer
	if err := run(t.Context(), []string{"--backend", "mock", "query", "--source", "tasks", "--limit", "1", "--filter", `{"completed":false}`}, &w, &ew); err != nil {
		t.Fatal(err)
	}
	text := w.String()
	if strings.Contains(text, "<nil>") || !strings.Contains(text, "--cursor") || !strings.Contains(text, "hits=1") || strings.Contains(text, "raw 0,") {
		t.Fatalf("query presentation: %s", text)
	}
}

func TestWorkflowCLIFollowsSelectedLinks(t *testing.T) {
	t.Setenv("SFS_STORAGE_TYPE", "memory")
	for _, command := range []string{"research", "ask"} {
		var out, ew bytes.Buffer
		err := run(t.Context(), []string{"--config", "../../config.demo.json", command, "评审会", "--sources", "meetings,minutes", "--fetch-top", "1", "--fetch-related", "1"}, &out, &ew)
		if err != nil || !strings.Contains(out.String(), "最终决策由张三确认") {
			t.Fatalf("%s: %v %.180s %.180s", command, err, out.String(), ew.String())
		}
	}
}

func TestIsLoopbackListen(t *testing.T) {
	tests := []struct {
		address string
		want    bool
	}{
		{address: "127.0.0.1:3765", want: true},
		{address: "localhost:3765", want: true},
		{address: "[::1]:3765", want: true},
		{address: ":3765", want: false},
		{address: "0.0.0.0:3765", want: false},
		{address: "192.168.1.10:3765", want: false},
		{address: "invalid", want: false},
	}
	for _, test := range tests {
		if got := isLoopbackListen(test.address); got != test.want {
			t.Errorf("isLoopbackListen(%q)=%v, want %v", test.address, got, test.want)
		}
	}
}

func TestCLIAskDisabledReturnsUnsupported(t *testing.T) {
	t.Setenv("SFS_AI_ENABLED", "false")
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"--backend", "mock", "--session-dir", t.TempDir(), "ask", "A 项目为什么延期"}, &stdout, &stderr)
	if err == nil || kernel.DetailFromError(err).Type != kernel.ErrUnsupported {
		t.Fatalf("expected unsupported ask error, got %v; stderr=%s", err, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("ask wrote output before failing: %s", stdout.String())
	}
}

func TestCLIMigrateSessionsIsIdempotent(t *testing.T) {
	sourceDir := t.TempDir()
	database := filepath.Join(t.TempDir(), "sessions.db")
	now := time.Now().UTC().Truncate(time.Second)
	snapshot := kernel.SessionSnapshot{
		ID:        "rs_0123456789abcdefabcd",
		ScopeKey:  "test-scope",
		CreatedAt: now.Add(-time.Minute),
		ExpiresAt: now.Add(time.Hour),
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(sourceDir, snapshot.ID+".json")
	if err := os.WriteFile(sourcePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	first := runMigration(t, sourceDir, database)
	if first.Scanned != 1 || first.Imported != 1 || first.Skipped != 0 {
		t.Fatalf("first migration report=%+v", first)
	}
	second := runMigration(t, sourceDir, database)
	if second.Scanned != 1 || second.Imported != 0 || second.AlreadyPresent != 1 || second.Skipped != 1 {
		t.Fatalf("second migration report=%+v", second)
	}
	after, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, raw) {
		t.Fatal("migration modified the source session file")
	}
}

func runMigration(t *testing.T, sourceDir, database string) session.JSONImportReport {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"--output", "json", "migrate", "sessions", "--from", sourceDir, "--to", database}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("migrate sessions: %v; stderr=%s", err, stderr.String())
	}
	var report session.JSONImportReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode migration report: %v; stdout=%s", err, stdout.String())
	}
	return report
}
