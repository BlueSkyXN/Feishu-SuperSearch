package kernel

import "testing"

func TestInvalidDocumentSelections(t *testing.T) {
	negative := -1
	for _, s := range []DocumentSelection{
		{}, {Scope: "full"}, {Scope: "keyword"}, {Scope: "keyword", Keyword: " "}, {Scope: "keyword", Keyword: "x", StartBlockID: "b"},
		{Scope: "outline"}, {Scope: "section"}, {Scope: "range"}, {Scope: "range", EndBlockID: "b", Keyword: "x"},
		{Scope: "section", StartBlockID: "b", EndBlockID: "c"}, {Scope: "keyword", Keyword: "x", ContextAfter: -1},
		{Scope: "range", StartBlockID: "b", MaxDepth: &negative},
	} {
		if s.Validate(ProjectionContent) == nil {
			t.Errorf("invalid selection accepted: %+v", s)
		}
	}
	s := DocumentSelection{Scope: "outline", ContextBefore: 1}
	if s.Validate(ProjectionStructure) == nil {
		t.Error("outline accepted surrounding blocks")
	}
	s = DocumentSelection{Scope: "section", StartBlockID: "b"}
	if s.Validate(ProjectionRelations|ProjectionContent) == nil {
		t.Error("accepted unrelated projections")
	}
}
