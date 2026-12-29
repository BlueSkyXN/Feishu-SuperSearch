package minute

import (
	"slices"
	"testing"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func TestFinalizeDistinguishesChaptersFromRequestedTranscript(t *testing.T) {
	chapter := kernel.Artifact{
		Projection: kernel.ProjectionHead | kernel.ProjectionStructure,
		Summary:    &kernel.NativeSummary{Chapters: []map[string]any{{"title": " "}, {"title": "验收", "summary_content": "周五复查"}}},
	}
	got, err := Finalize(chapter, kernel.ProjectionStructure|kernel.ProjectionContent)
	detail := kernel.DetailFromError(err)
	if detail == nil || detail.Subtype != "partial_projection" || !slices.Equal(detail.Details["missing_projection"].([]string), []string{"content"}) || got.Projection.Has(kernel.ProjectionContent) || len(got.Chunks) != 1 || got.Chunks[0].ID != "chapter_2" || got.Chunks[0].Text != "验收\n周五复查" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if out, err := Finalize(chapter, kernel.ProjectionContent); err == nil || kernel.DetailFromError(err).Subtype != "missing_projection" || !out.Projection.Empty() {
		t.Fatalf("chapter substituted for missing transcript: %+v err=%v", out, err)
	}
	if out, err := Finalize(chapter, kernel.ProjectionStructure); err != nil || out.Projection != chapter.Projection || len(out.Chunks) != 1 {
		t.Fatalf("chapter-only request failed: %+v err=%v", out, err)
	}
}
