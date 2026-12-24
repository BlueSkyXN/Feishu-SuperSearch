package messagectx

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

var (
	linkPattern  = regexp.MustCompile(`(?i)https?://[^\s\p{Z}"'<>「」《》（），。；、！？]+`)
	documentPath = regexp.MustCompile(`^/(docx|docs|wiki|sheets|base|file)/([A-Za-z0-9_-]+)/?$`)
)

// DocumentRefs 先分离完整链接再检查域名和路径，避免把其他网站的跳转参数当成飞书文档。
// 保留首个链接的查询参数和锚点，按对象而不是按 URL 去重。
func DocumentRefs(text, scope string) []kernel.ObjectRef {
	var refs []kernel.ObjectRef
	seen := map[string]bool{}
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
