package fusion

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func TestTopFetchItemsAllocatesOnlyForReadableHits(t *testing.T) {
	candidates := make([]kernel.Candidate, 512)
	content := func(kernel.Candidate) kernel.ProjectionSet { return kernel.ProjectionContent }
	if items := TopFetchItems(candidates, math.MaxInt, content); cap(items) != 0 {
		t.Fatalf("reserved %d fetches without a readable candidate", cap(items))
	}
	candidates[len(candidates)-1] = kernel.Candidate{Ref: kernel.ObjectRef{CanonicalID: "only"}, AvailableProjection: kernel.ProjectionContent}
	items := TopFetchItems(candidates, math.MaxInt, content)
	if len(items) != 1 || items[0].Ref.CanonicalID != "only" || cap(items) >= len(candidates) {
		t.Fatalf("selected=%d capacity=%d", len(items), cap(items))
	}
}

func TestTopFetchItemsCombinesReadableFieldsWithoutChangingOrder(t *testing.T) {
	doc := kernel.Candidate{Ref: kernel.ObjectRef{ScopeKey: "s", NativeID: "a", Kind: kernel.KindDocument}, Kind: kernel.KindDocument, AvailableProjection: kernel.ProjectionContent}
	other := doc
	other.Ref.NativeID = "b"
	more := doc
	more.Ref.CanonicalID = kernel.BuildCanonicalID("s", doc.Kind, "a")
	more.AvailableProjection = kernel.ProjectionStructure | kernel.ProjectionAttachments
	want := func(kernel.Candidate) kernel.ProjectionSet {
		return kernel.ProjectionContent | kernel.ProjectionStructure
	}
	got := TopFetchItems([]kernel.Candidate{{AvailableProjection: kernel.ProjectionContent}, doc, other, more}, 1, want)
	if len(got) != 1 || got[0].Ref.NativeID != "a" || got[0].Projection != kernel.ProjectionContent|kernel.ProjectionStructure {
		t.Fatalf("selection=%+v", got)
	}
	if got := TopFetchItems([]kernel.Candidate{doc}, 0, want); len(got) != 0 {
		t.Fatalf("unexpected reads: %v", got)
	}
}

func TestFuseRecencyUsesOneReferenceTime(t *testing.T) {
	now := time.Now().UTC()
	timestamp := now.Add(-time.Hour)
	candidates := []kernel.Candidate{
		{Ref: kernel.ObjectRef{NativeID: "a", Kind: kernel.KindDocument}, Source: kernel.SourceDocs, NativeRank: 1, Timestamp: &timestamp},
		{Ref: kernel.ObjectRef{NativeID: "b", Kind: kernel.KindMessage}, Source: kernel.SourceMessages, NativeRank: 1, Timestamp: &timestamp},
	}
	for range 128 {
		got, _ := Fuse("", candidates, 2, Config{}, "scope")
		if got[0].Ref.NativeID != "a" || got[0].FusedScore != got[1].FusedScore {
			t.Fatalf("equal ranks/timestamps must tie-break by canonical ID: %+v", got)
		}
	}
	// A supplied time fixes both scores and order, including on a recency
	// boundary, independently of the machine clock or input order.
	cfg := Config{ReferenceTime: timestamp.Add(30 * 24 * time.Hour)}
	want, _ := Fuse("", candidates, 2, cfg, "scope")
	candidates[0], candidates[1] = candidates[1], candidates[0]
	got, _ := Fuse("", candidates, 2, cfg, "scope")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fixed reference time changed output: got=%+v want=%+v", got, want)
	}
}

func TestFuseDeduplicatesAndCombinesDiscoveries(t *testing.T) {
	now := time.Now().UTC()
	ref := kernel.ObjectRef{Kind: kernel.KindDocument, NativeID: "d1", CanonicalID: "feishu:test:document:d1"}
	a := kernel.Candidate{Ref: ref, Source: kernel.SourceDocs, Kind: kernel.KindDocument, Title: "A 项目延期", NativeRank: 1, Timestamp: &now, DiscoveredBy: []kernel.Discovery{{ProviderID: "docs", Source: kernel.SourceDocs, Rank: 1}}}
	b := kernel.Candidate{Ref: ref, Source: kernel.SourceDocs, Kind: kernel.KindDocument, Title: "A 项目延期完整方案", Snippet: "测试环境延迟", NativeRank: 2, DiscoveredBy: []kernel.Discovery{{ProviderID: "messages", Source: kernel.SourceMessages, Rank: 2}}}
	got, unique := Fuse("A 项目延期", []kernel.Candidate{a, b}, 10, Config{UseQuota: false}, "test")
	if unique != 1 || len(got) != 1 {
		t.Fatalf("unique=%d len=%d", unique, len(got))
	}
	if len(got[0].DiscoveredBy) != 2 {
		t.Fatalf("discoveries=%v", got[0].DiscoveredBy)
	}
	if got[0].Title != "A 项目延期完整方案" {
		t.Fatalf("merge did not retain richer title: %q", got[0].Title)
	}
	if got[0].FusedScore <= 0 {
		t.Fatal("score not assigned")
	}
}

func TestCanonicalizeRebindsProviderScopeToCallerIdentity(t *testing.T) {
	candidate := kernel.Candidate{
		Ref:    kernel.ObjectRef{Platform: "feishu", ScopeKey: "provider-selected", Kind: kernel.KindDocument, NativeID: "dox_1", CanonicalID: "feishu:provider-selected:document:dox_1"},
		Source: kernel.SourceDocs,
		Kind:   kernel.KindDocument,
	}
	one := Canonicalize(candidate, "scope-one")
	two := Canonicalize(candidate, "scope-two")
	if one.Ref.ScopeKey != "scope-one" || one.Ref.CanonicalID != "feishu:scope-one:document:dox_1" {
		t.Fatalf("one=%+v", one.Ref)
	}
	if two.Ref.ScopeKey != "scope-two" || two.Ref.CanonicalID != "feishu:scope-two:document:dox_1" || one.Ref.CanonicalID == two.Ref.CanonicalID {
		t.Fatalf("two=%+v", two.Ref)
	}
}
