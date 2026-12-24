package larkcli

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func TestDocFolderAndWikiSpaceCannotBeCombined(t *testing.T) {
	runner := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"results":[]}}`)}}
	p := providerForSource(t, runner, Config{}, kernel.SourceDocs)
	_, err := p.Search(t.Context(), kernel.ProviderSearchRequest{Query: "测试", Filters: kernel.SearchFilters{FolderTokens: []string{"fld_example"}, SpaceIDs: []string{"space_example"}}})
	if err == nil || kernel.DetailFromError(err).Type != kernel.ErrInvalidRequest || len(runner.calls) > 0 {
		t.Fatalf("conflicting scopes reached provider: calls=%d err=%v", len(runner.calls), err)
	}
}

func TestSearchFiltersMatchArgumentsAcrossSources(t *testing.T) {
	after := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
	completed := false
	f := kernel.SearchFilters{After: &after, PersonIDs: []string{"ou_a", "ou_b"}, Completed: &completed}
	for _, tc := range []struct {
		source           kernel.SourceID
		peopleFlag       string
		applied, ignored []string
	}{
		{kernel.SourceMeetings, "--participant-ids", []string{"after", "person_ids"}, []string{"completed"}},
		{kernel.SourceMinutes, "--participant-ids", []string{"after", "person_ids"}, []string{"completed"}},
		{kernel.SourceCalendar, "--attendee-ids", []string{"after", "person_ids"}, []string{"completed"}},
		{kernel.SourceTasks, "--assignee", []string{"completed", "person_ids"}, []string{"after"}},
		{kernel.SourceMail, "", nil, []string{"after", "completed", "person_ids"}},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"items":[]}}`)}}
			p := providerForSource(t, r, Config{}, tc.source)
			page, err := p.Search(t.Context(), kernel.ProviderSearchRequest{Query: "项目", Filters: f, Cursor: "next", PageSize: 5})
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Join(r.last.Args, " ")
			if !strings.Contains(args, "--page-token next") || (tc.peopleFlag != "" && !strings.Contains(args, tc.peopleFlag+" ou_a,ou_b")) {
				t.Fatalf("args: %s", args)
			}
			if page.Filters == nil || !reflect.DeepEqual(tc.applied, page.Filters.Applied) || !reflect.DeepEqual(tc.ignored, page.Filters.Ignored) {
				t.Fatalf("filters=%+v args=%s", page.Filters, args)
			}
		})
	}
}

func TestTaskSearchUsesCurrentBooleanAndPaginationFlags(t *testing.T) {
	completed := false
	args, err := tasksSearchArgs(kernel.ProviderSearchRequest{
		Query:    "launch",
		PageSize: 25,
		Cursor:   "next-page",
		Filters:  kernel.SearchFilters{Completed: &completed, PersonIDs: []string{"ou_a", "ou_b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--page-token next-page", "--completed=false", "--assignee ou_a,ou_b"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "--page-size") {
		t.Fatalf("task +search does not support --page-size: %q", joined)
	}
}

func TestTaskQueryReportsIgnoredFieldsAndValidatesBoolean(t *testing.T) {
	r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"tasks":[]}}`)}}
	p := providerForSource(t, r, Config{}, kernel.SourceTasks)
	req := kernel.ProviderQueryRequest{Filter: map[string]any{"completed": false, "assignee": "ou_demo", "query": "测试", "unsupported": "x"}, Cursor: "p2", Sort: []kernel.SortSpec{{Field: "name"}}}
	page, err := p.Query(t.Context(), req)
	if err != nil || !strings.Contains(strings.Join(r.last.Args, " "), "--query 测试 --completed=false --assignee ou_demo --page-token p2") ||
		page.Filters == nil || !reflect.DeepEqual(page.Filters.Ignored, []string{"sort", "unsupported"}) || !reflect.DeepEqual(page.Filters.Applied, []string{"assignee", "completed", "query"}) {
		t.Fatalf("args=%v page=%+v error=%v", r.last.Args, page, err)
	}
	req.Filter["completed"] = "maybe"
	if _, err := p.Query(t.Context(), req); err == nil || kernel.DetailFromError(err).Type != kernel.ErrInvalidRequest || len(r.calls) != 1 {
		t.Fatalf("invalid filter reached CLI: %v", err)
	}
}

func TestMessageSearchPreservesAllChatAndSenderFilters(t *testing.T) {
	args, err := messagesSearchArgs(kernel.ProviderSearchRequest{
		Query:   "launch",
		Filters: kernel.SearchFilters{ChatIDs: []string{"oc_a", "oc_b"}, SenderIDs: []string{"ou_a", "ou_b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--chat-id oc_a,oc_b", "--sender ou_a,ou_b"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args %q missing %q", joined, want)
		}
	}
}

func TestEveryLarkCLIOperationHasCapabilityProbe(t *testing.T) {
	for _, spec := range BuiltinSpecs() {
		for operation, enabled := range spec.Descriptor.Operations {
			if !enabled {
				continue
			}
			_, explicit := spec.OperationProbes[operation]
			usesPrimary := (operation == kernel.OpSearch && spec.SearchArgs != nil) ||
				(operation == kernel.OpQuery && spec.QueryArgs != nil) ||
				(operation == kernel.OpResolve && spec.Descriptor.Source == kernel.SourcePeople)
			if !explicit && !usesPrimary {
				t.Fatalf("provider %s operation %s has no capability probe", spec.Descriptor.ID, operation)
			}
		}
	}
}
