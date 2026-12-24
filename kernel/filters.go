package kernel

import "slices"

// FilterUsage 只记录本次实际使用和未使用的条件名，不回传过滤值。
// 缺少报告表示 Provider 没有提供这项信息。
type FilterUsage struct {
	Applied []string `json:"applied,omitempty"`
	Ignored []string `json:"ignored,omitempty"`
}

func (f SearchFilters) Usage(supported ...string) *FilterUsage {
	var fields []string
	include := func(name string, present bool) {
		if present {
			fields = append(fields, name)
		}
	}
	include("after", f.After != nil)
	include("before", f.Before != nil)
	include("sender_ids", len(f.SenderIDs) > 0)
	include("person_ids", len(f.PersonIDs) > 0)
	include("chat_ids", len(f.ChatIDs) > 0)
	include("doc_types", len(f.DocTypes) > 0)
	include("folder_tokens", len(f.FolderTokens) > 0)
	include("space_ids", len(f.SpaceIDs) > 0)
	include("mine", f.Mine)
	include("completed", f.Completed != nil)
	include("only_title", f.OnlyTitle)
	for key := range f.Extra {
		include("extra."+key, true)
	}
	return classifyFilters(fields, supported)
}

// FilterUsage 将对象内 Query 中未执行的过滤和排序条件也带回调用方。
func (r ProviderQueryRequest) FilterUsage(supported ...string) *FilterUsage {
	var fields []string
	for name := range r.Filter {
		fields = append(fields, name)
	}
	if len(r.Sort) > 0 {
		fields = append(fields, "sort")
	}
	return classifyFilters(fields, supported)
}

func classifyFilters(fields, supported []string) *FilterUsage {
	if len(fields) == 0 {
		return nil
	}
	slices.Sort(fields)
	var usage FilterUsage
	for _, name := range slices.Compact(fields) {
		if slices.Contains(supported, name) {
			usage.Applied = append(usage.Applied, name)
		} else {
			usage.Ignored = append(usage.Ignored, name)
		}
	}
	return &usage
}
