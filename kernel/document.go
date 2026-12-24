package kernel

import (
	"fmt"
	"strings"
)

// DocumentSelection 限定单次 Fetch 的读取范围。省略时沿用普通全文读取。
type DocumentSelection struct {
	Scope         string `json:"scope"`
	Keyword       string `json:"keyword,omitempty"`
	StartBlockID  string `json:"start_block_id,omitempty"`
	EndBlockID    string `json:"end_block_id,omitempty"`
	ContextBefore int    `json:"context_before,omitempty"`
	ContextAfter  int    `json:"context_after,omitempty"`
	MaxDepth      *int   `json:"max_depth,omitempty"`
}

func (d *DocumentSelection) Validate(projection ProjectionSet) error {
	if d == nil {
		return nil
	}
	if d.ContextBefore < 0 || d.ContextAfter < 0 || (d.MaxDepth != nil && *d.MaxDepth < 0) {
		return fmt.Errorf("context_before、context_after 和 max_depth 不能为负数")
	}
	for _, v := range []string{d.StartBlockID, d.EndBlockID, d.Keyword} {
		if v != "" && (strings.TrimSpace(v) == "" || strings.ContainsRune(v, 0)) {
			return fmt.Errorf("关键词和块 ID 不能只有空白或包含空字符")
		}
	}
	if d.Scope != "keyword" && d.Keyword != "" {
		return fmt.Errorf("只有 keyword 范围接受 keyword 参数")
	}
	if d.Scope != "range" && (d.EndBlockID != "" || (d.Scope != "section" && d.StartBlockID != "")) {
		return fmt.Errorf("section 只接受起始块，range 接受起始块和结束块")
	}
	switch d.Scope {
	case "outline":
		if d.ContextBefore != 0 || d.ContextAfter != 0 || projection != ProjectionStructure {
			return fmt.Errorf("目录读取请只指定 structure，不传上下文块数")
		}
		return nil
	case "keyword":
		if d.Keyword == "" {
			return fmt.Errorf("keyword 范围需要 keyword")
		}
	case "section":
		if d.StartBlockID == "" {
			return fmt.Errorf("section 范围需要 start_block_id")
		}
	case "range":
		if d.StartBlockID == "" && d.EndBlockID == "" {
			return fmt.Errorf("range 范围需要 start_block_id 或 end_block_id")
		}
	default:
		return fmt.Errorf("document.scope 请选择 outline、keyword、section 或 range")
	}
	if !projection.Has(ProjectionContent) || projection&^(ProjectionContent|ProjectionStructure) != 0 {
		return fmt.Errorf("文档片段需要 content，可同时指定 structure")
	}
	return nil
}
