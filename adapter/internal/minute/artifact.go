// Package minute 统一处理两个飞书后端返回的妙记章节和缺失字段。
package minute

import (
	"strconv"
	"strings"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

// Finalize 保留实际拿到的请求内容，章节摘要不能代替逐字稿。
func Finalize(a kernel.Artifact, want kernel.ProjectionSet) (kernel.Artifact, error) {
	if a.Summary != nil {
		for i, ch := range a.Summary.Chapters {
			var parts []string
			for _, key := range []string{"title", "summary_content", "text", "content"} {
				if value, _ := ch[key].(string); strings.TrimSpace(value) != "" {
					parts = append(parts, strings.TrimSpace(value))
				}
			}
			if len(parts) > 0 {
				a.Chunks = append(a.Chunks, kernel.ContentChunk{ID: "chapter_" + strconv.Itoa(i+1), Kind: "chapter", Text: strings.Join(parts, "\n")})
			}
		}
	}
	missing := want.Missing(a.Projection)
	if missing.Empty() {
		return a, nil
	}
	detail := &kernel.ErrorDetail{
		Type: kernel.ErrVersionIncompatible, ProviderID: a.Provenance.ProviderID, Source: kernel.SourceMinutes,
		Message: "妙记未返回请求的内容：" + missing.String(),
		Details: map[string]any{"missing_projection": missing.Strings()},
	}
	// 仅返回头信息或空关系，不能视为读到了摘要、章节或逐字稿。
	if !a.Projection.Any(want & (kernel.ProjectionSummary | kernel.ProjectionContent | kernel.ProjectionStructure)) {
		detail.Subtype = "missing_projection"
		return kernel.Artifact{}, detail
	}
	detail.Subtype = "partial_projection"
	return a, detail
}
