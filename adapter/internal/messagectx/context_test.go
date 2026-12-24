package messagectx

import (
	"testing"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func TestMessageOwnsItsChatOrThread(t *testing.T) {
	m := map[string]any{"chat_id": "  ", "quoted": map[string]any{"chat_id": "oc_other"}, "thread_id": nil}
	if Metadata(m) != nil || Container(m) != nil {
		t.Fatal("borrowed context from a quoted message")
	}
	m["thread_id"] = "omt_topic"
	if c := Container(m); c == nil || c.Kind != kernel.KindThread || c.ID != "omt_topic" {
		t.Fatalf("missing thread: %+v", c)
	}
	m["chat_id"], m["chat_name"] = "oc_group", "项目群"
	if c := Container(m); c == nil || c.Kind != kernel.KindChat || c.ID != "oc_group" || c.Title != "项目群" {
		t.Fatalf("missing chat: %+v", c)
	}
	if data := Metadata(m); data["scope"] != "metadata" || data["chat_id"] != "oc_group" || data["thread_id"] != "omt_topic" {
		t.Fatalf("missing metadata: %+v", data)
	}
}
