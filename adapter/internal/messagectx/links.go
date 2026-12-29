package messagectx

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

var (
	linkPattern  = regexp.MustCompile(`(?i)https?://[^\s\p{Z}"'<>「」《》（），。；、！？]+`)
	documentPath = regexp.MustCompile(`^/(docx|docs|wiki|sheets|base|file)/([A-Za-z0-9_-]+)/?$`)
)

// Content 只取当前消息的正文。详情使用 body.content，部分命令直接返回正文或文本字段。
func Content(message map[string]any) any {
	body, _ := message["body"].(map[string]any)
	for _, v := range []any{body["content"], message["content"], body["markdown"], message["markdown"], message["text"]} {
		if text, ok := v.(string); ok && strings.TrimSpace(text) == "" {
			continue
		}
		if v != nil {
			return v
		}
	}
	return message["body"]
}

// DocumentRefs 先分离完整链接再检查域名和路径，避免把其他网站的跳转参数当成飞书文档。
// 保留首个链接的查询参数和锚点，按对象而不是按 URL 去重。
func DocumentRefs(message map[string]any, text, scope string) []kernel.ObjectRef {
	var refs []kernel.ObjectRef
	seen := map[string]bool{}
	// 富文本的可见文字只有链接标题，href 单独存放在 a 元素里。
	// 只解析消息正文中的锚点，不从引用的消息或卡片配置中提取目标。
	content := Content(message)
	if raw, ok := content.(string); ok && strings.Contains(raw, `"href"`) {
		var value any
		if json.Unmarshal([]byte(raw), &value) == nil {
			content = value
		}
	}
	var anchors []string
	var visit func(any)
	visit = func(value any) {
		switch v := value.(type) {
		case []any:
			for _, part := range v {
				visit(part)
			}
		case map[string]any:
			if href, ok := v["href"].(string); ok && v["tag"] == "a" {
				anchors = append(anchors, href)
			}
			visit(v["content"])
			visit(v["elements"])
		}
	}
	visit(content)
	if len(anchors) > 0 {
		text += "\n" + strings.Join(anchors, "\n")
	}
	for _, raw := range linkPattern.FindAllString(text, -1) {
		raw = strings.TrimRight(raw, ".,;:!?)]}")
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Port() != "" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if host != "feishu.cn" && !strings.HasSuffix(host, ".feishu.cn") && host != "larksuite.com" && !strings.HasSuffix(host, ".larksuite.com") {
			continue
		}
		match := documentPath.FindStringSubmatch(u.EscapedPath())
		if match == nil {
			continue
		}
		kind := kernel.KindDocument
		switch match[1] {
		case "sheets":
			kind = kernel.KindSheet
		case "base":
			kind = kernel.KindBase
		case "file":
			kind = kernel.KindAttachment
		}
		id := kernel.BuildCanonicalID(scope, kind, match[2])
		if !seen[id] {
			seen[id] = true
			refs = append(refs, kernel.ObjectRef{Platform: "feishu", ScopeKey: scope, Kind: kind, NativeID: match[2], CanonicalID: id, Source: kernel.SourceDocs, URL: raw})
		}
	}
	return refs
}
