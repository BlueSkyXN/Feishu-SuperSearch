// Package messagectx 从飞书消息本身提取会话和话题信息。引用消息里的群不属于当前消息。
package messagectx

import (
	"strings"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func Metadata(message map[string]any) map[string]any {
	var info map[string]any
	for _, key := range []string{"chat_id", "chat_name", "chat_type", "thread_id", "root_id", "parent_id"} {
		if value, _ := message[key].(string); strings.TrimSpace(value) != "" {
			if info == nil {
				info = map[string]any{"scope": "metadata"}
			}
			info[key] = value
		}
	}
	return info
}

func Container(message map[string]any) *kernel.Container {
	if id, _ := message["chat_id"].(string); strings.TrimSpace(id) != "" {
		title, _ := message["chat_name"].(string)
		return &kernel.Container{Kind: kernel.KindChat, ID: id, Title: title}
	}
	if id, _ := message["thread_id"].(string); strings.TrimSpace(id) != "" {
		return &kernel.Container{Kind: kernel.KindThread, ID: id}
	}
	return nil
}
