package larkcli

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/BlueSkyXN/Feishu-SuperSearch/adapter/internal/messagectx"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

// 历史消息走显式 Query，单条消息的 Fetch 只描述所属会话，不自动拉取周边聊天。
func messageHistoryArgs(r kernel.ProviderQueryRequest) ([]string, error) {
	if r.Container == nil || r.Container.NativeID == "" {
		return nil, fmt.Errorf("消息历史需要 container.kind 和 container.native_id")
	}
	id := r.Container.NativeID
	if err := validateDetailID(id); err != nil {
		return nil, fmt.Errorf("请在 container.native_id 中填写单个会话、消息或话题 ID")
	}
	chat := r.Container.Kind == kernel.KindChat
	var args []string
	switch {
	case chat && strings.HasPrefix(id, "oc_"):
		args = []string{"im", "+chat-messages-list", "--chat-id", id}
	case r.Container.Kind == kernel.KindMessage && strings.HasPrefix(id, "om_"),
		r.Container.Kind == kernel.KindThread && strings.HasPrefix(id, "omt_"):
		args = []string{"im", "+threads-messages-list", "--thread", id}
	default:
		return nil, fmt.Errorf("会话历史使用 chat 和 oc_ ID，话题回复使用 message 和 om_ ID 或 thread 和 omt_ ID")
	}
	if len(r.Sort) != 0 {
		return nil, fmt.Errorf("消息历史请通过 filter.order 指定 asc 或 desc")
	}
	for key := range r.Filter {
		switch key {
		case "order":
		case "after", "before":
			if !chat {
				return nil, fmt.Errorf("只有会话历史支持 after 和 before，话题回复请使用游标翻页")
			}
		default:
			return nil, fmt.Errorf("消息历史不支持过滤条件 %q，请使用 feishu_search 搜索关键词", key)
		}
	}
	if v, ok := r.Filter["order"]; ok {
		order, _ := v.(string)
		if order != "asc" && order != "desc" {
			return nil, fmt.Errorf("filter.order 只能是 asc 或 desc")
		}
		args = append(args, "--order", order)
	}
	var start time.Time
	for _, field := range []struct{ name, flag string }{{"after", "--start"}, {"before", "--end"}} {
		v, ok := r.Filter[field.name]
		if !ok {
			continue
		}
		raw, _ := v.(string)
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, fmt.Errorf("filter.%s 请使用带时区的 RFC3339 时间", field.name)
		}
		if field.name == "after" {
			start = t
		} else if !start.IsZero() && !start.Before(t) {
			return nil, fmt.Errorf("after 必须早于 before")
		}
		args = append(args, field.flag, raw)
	}
	args = append(args, "--page-size", strconv.Itoa(min(r.Limit, 50)))
	if r.Cursor != "" {
		args = append(args, "--page-token", r.Cursor)
	}
	return args, nil
}

func annotateHistory(page *kernel.CandidatePage, data any, r kernel.ProviderQueryRequest) error {
	raw := asMap(data)
	if nested, ok := raw["data"].(map[string]any); ok {
		raw = nested
	}
	items, ok := raw["messages"].([]any)
	if !ok || len(items) != len(page.Candidates) {
		return &kernel.ErrorDetail{Type: kernel.ErrVersionIncompatible, Source: kernel.SourceMessages, Message: "消息历史响应缺少有效的 messages 数组"}
	}
	for i := range page.Candidates {
		c := &page.Candidates[i]
		item, _ := items[i].(map[string]any)
		if id, _ := item["message_id"].(string); id == "" || id != c.Ref.NativeID {
			return kernel.NewError(kernel.ErrVersionIncompatible, "消息历史缺少消息自身的 message_id")
		}
		c.Provenance.Operation = "query"
		if r.Container.Kind == kernel.KindChat {
			c.Container = &kernel.Container{Kind: kernel.KindChat, ID: r.Container.NativeID}
		} else if threadID, _ := raw["thread_id"].(string); threadID != "" {
			c.Container = &kernel.Container{Kind: kernel.KindThread, ID: threadID}
		}
		if c.Container != nil {
			c.Projection |= kernel.ProjectionContext
		}
	}
	return nil
}

// 单条 GET 返回 items，批量读取已按 ID 拆成独立消息。
func messageItem(data map[string]any, id string) map[string]any {
	if data["message_id"] == nil {
		if nested, ok := data["data"].(map[string]any); ok {
			data = nested
		}
	}
	if items, ok := data["items"].([]any); ok {
		for _, raw := range items {
			if item, ok := raw.(map[string]any); ok && item["message_id"] == id {
				return item
			}
		}
		return nil
	}
	return data
}

// 只读取消息自身的标识和参与人。递归扫描整条消息会把引用、转发或卡片配置中的对象归给它。
func messageRelationTokens(msg map[string]any, keys []string) map[string][]string {
	tokens := map[string][]string{}
	add := func(m map[string]any, key string) {
		if id, ok := m[key].(string); ok {
			tokens[key] = append(tokens[key], id)
		} else if ids, ok := m[key].([]any); ok {
			for _, value := range ids {
				if id, ok := value.(string); ok {
					tokens[key] = append(tokens[key], id)
				}
			}
		}
	}
	for _, key := range keys {
		add(msg, key)
	}
	body, content := asMap(msg["body"]), asMap(messagectx.Content(msg))
	for _, key := range []string{"doc_token", "document_id"} {
		add(body, key)
		add(content, key)
	}
	add(asMap(msg["sender"]), "open_id")
	add(asMap(msg["chat_partner"]), "open_id")
	for _, mention := range toMapSlice(msg["mentions"]) {
		add(mention, "open_id")
		add(asMap(mention["id"]), "open_id")
	}
	return tokens
}

func contextMetadata(data map[string]any, ref kernel.ObjectRef) map[string]any {
	if ref.Source != kernel.SourceMail {
		return messagectx.Metadata(messageItem(data, ref.NativeID))
	}
	info := map[string]any{"scope": "metadata"}
	if mailbox, _, ok := strings.Cut(ref.NativeID, "/"); ok && mailbox != "" {
		info["mailbox_id"] = mailbox
	}
	for _, key := range []string{"thread_id", "mailbox_id", "user_mailbox_id"} {
		if value := findString(data, []string{key}); value != "" {
			info[key] = value
		}
	}
	if len(info) == 1 {
		return nil
	}
	return info
}
