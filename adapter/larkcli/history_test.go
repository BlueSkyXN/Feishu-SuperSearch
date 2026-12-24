package larkcli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func TestMessageProbesRestoreOnlyConfirmedReactionSupport(t *testing.T) {
	for _, all := range []bool{false, true} {
		thread := "--thread --order --page-size --page-token"
		if all {
			thread += " --no-reactions"
		}
		r := &fakeRunner{results: []CommandResult{
			{Stdout: []byte("--query --sender --page-size --page-token --no-reactions")},
			{Stdout: []byte("--chat-id --start --end --order --page-size --page-token --no-reactions")},
			{Stdout: []byte(thread)},
		}}
		p := providerForSource(t, r, Config{}, kernel.SourceMessages)
		p.version = "fixture"
		for _, op := range []kernel.Operation{kernel.OpSearch, kernel.OpQuery} {
			if _, err := p.HealthOperation(t.Context(), op, kernel.Identity{}); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := json.Marshal(kernel.ProviderCapability{Descriptor: p.Descriptor(), Version: p.version})
		if err != nil {
			t.Fatal(err)
		}
		var cached kernel.ProviderCapability
		if err := json.Unmarshal(raw, &cached); err != nil {
			t.Fatal(err)
		}
		if cached.Descriptor.SupportsSkippingReactions != all {
			t.Fatalf("cached unsupported reaction option: all=%v", all)
		}
		restart := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"messages":[]}}`)}}
		restored := providerForSource(t, restart, Config{}, kernel.SourceMessages)
		restored.RestoreCapability(cached)
		if _, err := restored.Search(t.Context(), kernel.ProviderSearchRequest{Query: "test"}); err != nil {
			t.Fatal(err)
		}
		for _, ref := range []kernel.ObjectRef{{Kind: kernel.KindChat, NativeID: "oc_demo"}, {Kind: kernel.KindThread, NativeID: "omt_demo"}} {
			if _, err := restored.Query(t.Context(), kernel.ProviderQueryRequest{Container: &ref, Limit: 5}); err != nil {
				t.Fatal(err)
			}
		}
		if len(restart.calls) != 3 {
			t.Fatalf("unexpected additional probes: %d", len(restart.calls))
		}
		for _, call := range restart.calls {
			if slices.Contains(call.Args, "--no-reactions") != all {
				t.Fatalf("all=%v args=%v", all, call.Args)
			}
		}
	}
}

func TestMessageCommandsOnlySkipReactionsWhenSupported(t *testing.T) {
	for _, supported := range []bool{false, true} {
		help := "--query --sender --page-token --page-size"
		if supported {
			help += " --no-reactions"
		}
		r := &fakeRunner{results: []CommandResult{{Stdout: []byte(help)}, {Stdout: []byte(`{"ok":true,"data":{"messages":[]}}`)}}}
		p := providerForSource(t, r, Config{}, kernel.SourceMessages)
		p.version = "fixture"
		if _, err := p.HealthOperation(t.Context(), kernel.OpSearch, kernel.Identity{}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Search(t.Context(), kernel.ProviderSearchRequest{Query: "fixture"}); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(r.last.Args, "--no-reactions") != supported {
			t.Fatalf("supported=%v args=%v", supported, r.last.Args)
		}
	}
}

func TestHistoryQueryMissingIDAndInvalidCursorFail(t *testing.T) {
	for _, raw := range []string{
		`{"ok":true,"data":{"messages":[{"sender":{"id":"ou_sender"},"content":"x"}]}}`,
		`{"ok":true,"data":{"messages":[],"has_more":true}}`,
		`{"ok":true,"data":{"items":[{"message_id":"foreign"}]}}`,
	} {
		p := providerForSource(t, &fakeRunner{result: CommandResult{Stdout: []byte(raw)}}, Config{}, kernel.SourceMessages)
		_, err := p.Query(t.Context(), kernel.ProviderQueryRequest{Container: &kernel.ObjectRef{Kind: kernel.KindChat, NativeID: "oc_test"}})
		if err == nil || kernel.DetailFromError(err).Type != kernel.ErrVersionIncompatible {
			t.Fatalf("malformed history accepted: %s err=%v", raw, err)
		}
	}
}

func TestHistoryQueriesUseExplicitContainerAndOnePage(t *testing.T) {
	for _, tc := range []struct {
		kind        kernel.ObjectKind
		id, command string
	}{
		{kernel.KindChat, "oc_group", "+chat-messages-list --chat-id oc_group"},
		{kernel.KindMessage, "om_root", "+threads-messages-list --thread om_root"},
		{kernel.KindThread, "omt_thread", "+threads-messages-list --thread omt_thread"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"messages":[{"message_id":"om_history","content":"这是第二个方案","sender":{"name":"测试用户"}}],"thread_id":"omt_thread","has_more":true,"page_token":"next"}}`)}}
			p := providerForSource(t, r, Config{}, kernel.SourceMessages)
			filter := map[string]any{"order": "asc"}
			if tc.kind == kernel.KindChat {
				filter["after"] = "2026-07-20T10:00:00+08:00"
				filter["before"] = "2026-07-20T10:05:00+08:00"
			}
			page, err := p.Query(t.Context(), kernel.ProviderQueryRequest{Container: &kernel.ObjectRef{Kind: tc.kind, NativeID: tc.id}, Filter: filter, Limit: 6, Cursor: "start", Identity: kernel.Identity{Profile: "work", Mode: kernel.IdentityUser}})
			if err != nil {
				t.Fatal(err)
			}
			cmd := strings.Join(r.last.Args, " ")
			for _, arg := range []string{tc.command, "--profile work", "--as user", "--page-token start", "--page-size 6", "--order asc"} {
				if !strings.Contains(cmd, arg) {
					t.Fatalf("missing %s in %s", arg, cmd)
				}
			}
			if strings.Contains(cmd, "--page-all") || len(r.calls) != 1 || (tc.kind == kernel.KindChat && !strings.Contains(cmd, "--start 2026-07-20T10:00:00+08:00 --end 2026-07-20T10:05:00+08:00")) {
				t.Fatalf("command: %s", cmd)
			}
			if len(page.Candidates) != 1 || !page.HasMore || page.NextCursor != "next" {
				t.Fatalf("page=%+v", page)
			}
			c := page.Candidates[0]
			if c.Snippet != "这是第二个方案" || c.Provenance.Operation != "query" || c.Container == nil || !c.Projection.Has(kernel.ProjectionContext) || c.Ref.NativeID != "om_history" {
				t.Fatalf("candidate=%+v", c)
			}
		})
	}
}

func TestHistoryRejectsUnknownOrAmbiguousScope(t *testing.T) {
	r := &fakeRunner{}
	p := providerForSource(t, r, Config{}, kernel.SourceMessages)
	chat := &kernel.ObjectRef{Kind: kernel.KindChat, NativeID: "oc_group"}
	for _, req := range []kernel.ProviderQueryRequest{
		{}, {Container: &kernel.ObjectRef{Kind: kernel.KindChat, NativeID: "om_wrong"}},
		{Container: &kernel.ObjectRef{Kind: kernel.KindMessage, NativeID: "om_a,om_b"}},
		{Container: &kernel.ObjectRef{Kind: kernel.KindThread, NativeID: "omt_topic"}, Filter: map[string]any{"after": "2026-07-01T01:00:00Z"}},
		{Container: chat, Filter: map[string]any{"after": "bad"}},
		{Container: chat, Filter: map[string]any{"order": "bad"}},
		{Container: chat, Filter: map[string]any{"query": "wrong tool"}},
		{Container: chat, Filter: map[string]any{"after": "2026-07-02T01:00:00Z", "before": "2026-07-01T01:00:00Z"}},
	} {
		if _, err := p.Query(t.Context(), req); err == nil || kernel.DetailFromError(err).Type != kernel.ErrInvalidRequest || len(r.calls) > 0 {
			t.Fatalf("req=%+v err=%v calls=%d", req, err, len(r.calls))
		}
	}
}
