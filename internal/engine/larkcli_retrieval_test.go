package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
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
