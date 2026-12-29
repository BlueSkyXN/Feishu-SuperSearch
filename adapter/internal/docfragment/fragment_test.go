package docfragment

import "testing"

func TestMatchesSingleCompleteFragment(t *testing.T) {
	for _, text := range []string{`<fragment/>`, `<?xml version="1.0"?> <fragment mode="keyword"><excerpt top-block-id="b">资料</excerpt></fragment>`, `<!-- tip --><fragment>上线 &amp; 验收</fragment>`} {
		if !Matches(text, "keyword") {
			t.Errorf("rejected fragment %s", text)
		}
	}
	for _, text := range []string{"", `<fragment>`, `<fragment mode="range"/>`, `<fragment/><p>whole document</p>`, `<p>everything</p>`, `plain <fragment/>`, `<fragment/><fragment/>`} {
		if Matches(text, "keyword") {
			t.Errorf("accepted invalid fragment %s", text)
		}
	}
}
