package kernel

import (
	"slices"
	"testing"
)

func TestFilterUsageIncludesExplicitFalseAndSortedNamesOnly(t *testing.T) {
	completed := false
	f := SearchFilters{Completed: &completed, PersonIDs: []string{"ou_example"}, Extra: map[string]any{"unsupported": "value", "owner_ids": []string{"owner"}}}
	got := f.Usage("completed", "extra.owner_ids")
	if !slices.Equal(got.Applied, []string{"completed", "extra.owner_ids"}) || !slices.Equal(got.Ignored, []string{"extra.unsupported", "person_ids"}) {
		t.Fatalf("usage=%+v", got)
	}
	q := ProviderQueryRequest{Filter: map[string]any{"query": "term", "extra": "value"}, Sort: []SortSpec{{Field: "name"}}}
	if got := q.FilterUsage("query"); !slices.Equal(got.Applied, []string{"query"}) || !slices.Equal(got.Ignored, []string{"extra", "sort"}) {
		t.Fatalf("usage=%+v", got)
	}
	if (SearchFilters{}).Usage() != nil || (ProviderQueryRequest{}).FilterUsage() != nil {
		t.Fatal("empty filters should not add a report")
	}
}
