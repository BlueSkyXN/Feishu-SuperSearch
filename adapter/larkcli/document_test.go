package larkcli

import (
	"strings"
	"testing"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func TestLegacyDocumentCommandPreservesFullFetchOnly(t *testing.T) {
	r := &fakeRunner{results: []CommandResult{
		{Stdout: []byte("--doc --doc-format")},
		{Stdout: []byte(`{"ok":true,"data":{"document":{"content":"body"}}}`)},
	}}
	p := providerForSource(t, r, Config{}, kernel.SourceDocs)
	p.version = "legacy"
	if _, err := p.HealthOperation(t.Context(), kernel.OpFetch, kernel.Identity{}); err != nil {
		t.Fatal(err)
	}
	if p.Descriptor().SupportsDocumentSelection {
		t.Fatal("scope advertised on an old CLI")
	}
	full := detailRequest(kernel.SourceDocs, "doc", kernel.ProjectionContent)
	if a, err := p.Fetch(t.Context(), []kernel.ProviderFetchRequest{full}); err != nil || len(a) != 1 || a[0].Chunks[0].Text != "body" {
		t.Fatalf("full=%v err=%v", a, err)
	}
	cached := providerForSource(t, r, Config{}, kernel.SourceDocs)
	cached.RestoreCapability(kernel.ProviderCapability{Descriptor: p.Descriptor(), Version: "legacy", Operations: map[kernel.Operation]kernel.ProviderOperationCapability{kernel.OpFetch: {Status: kernel.StatusOK}}})
	full.Document = &kernel.DocumentSelection{Scope: "keyword", Keyword: "x"}
	if _, err := cached.Fetch(t.Context(), []kernel.ProviderFetchRequest{full}); err == nil || kernel.DetailFromError(err).Type != kernel.ErrUnsupported || len(r.calls) != 2 {
		t.Fatalf("unsupported scope reached CLI: %v", err)
	}
}

func TestDocumentSelectionUsesXMLAnchorsAndRejectsUnscopedContent(t *testing.T) {
	depth := 0
	for _, tc := range []struct {
		selection  kernel.DocumentSelection
		projection kernel.ProjectionSet
		flags      string
	}{
		{kernel.DocumentSelection{Scope: "outline", MaxDepth: &depth}, kernel.ProjectionStructure, "--scope outline --max-depth 0"},
		{kernel.DocumentSelection{Scope: "keyword", Keyword: "上线|延期", ContextBefore: 1, ContextAfter: 2}, kernel.ProjectionContent, "--scope keyword --keyword 上线|延期 --context-before 1 --context-after 2"},
		{kernel.DocumentSelection{Scope: "section", StartBlockID: "block1"}, kernel.ProjectionContent, "--scope section --start-block-id block1"},
		{kernel.DocumentSelection{Scope: "range", StartBlockID: "block1", EndBlockID: "block2"}, kernel.ProjectionContent, "--scope range --start-block-id block1 --end-block-id block2"},
	} {
		t.Run(tc.selection.Scope, func(t *testing.T) {
			response := `{"ok":true,"data":{"document":{"content":"<fragment mode=\"` + tc.selection.Scope + `\"><h1 id=\"b1\">项目</h1></fragment>","revision_id":89,"reference_map":{"item":"value"}}}}`
			r := &fakeRunner{result: CommandResult{Stdout: []byte(response)}}
			p := providerForSource(t, r, Config{}, kernel.SourceDocs)
			req := detailRequest(kernel.SourceDocs, "doc", tc.projection)
			req.Document = &tc.selection
			out, err := p.Fetch(t.Context(), []kernel.ProviderFetchRequest{req})
			cmd := strings.Join(r.last.Args, " ")
			if err != nil || len(out) != 1 || !strings.Contains(cmd, "--doc-format xml --detail with-ids "+tc.flags) {
				t.Fatalf("%v %v %s", err, out, cmd)
			}
			a := out[0]
			if !a.Projection.Has(tc.projection) || a.Document == nil || len(a.Chunks) != 1 || a.Metadata["reference_map"] == nil || a.Metadata["content"] != nil || (tc.selection.Scope == "outline" && a.Projection.Has(kernel.ProjectionContent)) {
				t.Fatalf("invalid fragment: %+v", a)
			}
			for _, content := range []string{"<p>whole document</p>", `<fragment mode=\"other\"/>`} {
				r.result.Stdout = []byte(`{"ok":true,"data":{"document":{"content":"` + content + `"}}}`)
				if out, err := p.Fetch(t.Context(), []kernel.ProviderFetchRequest{req}); len(out) != 0 || err == nil || kernel.DetailFromError(err).Type != kernel.ErrVersionIncompatible {
					t.Fatalf("%+v %v", out, err)
				}
			}
		})
	}
}
