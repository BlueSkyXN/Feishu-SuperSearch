package larkcli

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func validateDetailID(id string) error {
	if _, err := safePathSegment(id, "native_id"); err != nil || strings.Contains(id, ",") || strings.IndexFunc(id, unicode.IsSpace) >= 0 {
		return kernel.NewError(kernel.ErrInvalidRequest, "每个 ref.native_id 只能包含一个对象 ID")
	}
	return nil
}

// 单条 GET 也可能包含多条消息。两种读取路径都只能使用请求的顶层 ID，
// 不能按数组下标配对或从引用消息里寻找 ID。
type detailIndex map[string]map[string]any

func indexDetails(source kernel.SourceID, data any) (detailIndex, string, error) {
	var key, idKey string
	switch source {
	case kernel.SourceMessages:
		key, idKey = "items", "message_id"
	case kernel.SourceMeetings:
		key, idKey = "meetings", "meeting_id"
	case kernel.SourceMinutes:
		key, idKey = "minutes", "minute_token"
	default:
		return nil, "", nil
	}
	root := asMap(data)
	if nested, ok := root["data"].(map[string]any); ok && root[idKey] == nil {
		root = nested
	}
	rows, ok := root[key].([]any)
	if !ok {
		if id, _ := root[idKey].(string); id != "" && root[key] == nil {
			return detailIndex{id: root}, "", nil
		}
		return nil, "", kernel.NewError(kernel.ErrVersionIncompatible, "详情响应缺少 "+key+" 数组")
	}
	index := make(detailIndex, len(rows))
	for _, raw := range rows {
		entry, _ := raw.(map[string]any)
		id, _ := entry[idKey].(string)
		if id == "" {
			continue
		}
		if _, exists := index[id]; exists {
			index[id] = nil // 重复 ID，无法唯一匹配。
		} else {
			index[id] = entry
		}
	}
	return index, key, nil
}

func (items detailIndex) lookup(id string, callErr error) (map[string]any, error) {
	item, present := items[id]
	reason, _ := item["error"].(string)
	switch {
	case reason != "":
		return nil, mapCLIError(&CLIError{Message: reason}, 1)
	case callErr != nil:
		return nil, callErr
	case !present:
		return nil, kernel.NewError(kernel.ErrNotFound, "详情未返回指定对象")
	case item == nil:
		return nil, kernel.NewError(kernel.ErrVersionIncompatible, "详情响应包含重复对象 ID")
	case item["status"] == "processing":
		return nil, &kernel.ErrorDetail{Type: kernel.ErrUpstreamTransient, Retryable: true, Message: "内容仍在生成，请稍后重试"}
	}
	return item, nil
}

func (p *Provider) selectSingleDetail(data any, id string) (any, error) {
	items, key, err := indexDetails(p.spec.Descriptor.Source, data)
	if err != nil || items == nil {
		return data, err
	}
	item, err := items.lookup(id, nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		// 保留单条调用的元数据层级，只移除不属于该对象的条目。
		root := asMap(data)
		if nested, ok := root["data"].(map[string]any); ok && root[key] == nil {
			root = nested
		}
		root[key] = []any{item}
	}
	return data, nil
}

func (p *Provider) canBatch(reqs []kernel.ProviderFetchRequest) bool {
	limits := p.spec.Descriptor.BatchLimits
	if len(reqs) < 2 || len(reqs) > limits.MaxFetchItems {
		return false
	}
	for _, r := range reqs {
		if r.Identity != reqs[0].Identity || r.SessionID != reqs[0].SessionID || r.Document != nil ||
			r.Projection.Any(limits.SingleItemProjection) || (limits.SameProjection && r.Projection != reqs[0].Projection) {
			return false
		}
	}
	return true
}

func (p *Provider) fetchBatch(ctx context.Context, reqs []kernel.ProviderFetchRequest) ([]kernel.Artifact, error) {
	d := p.spec.Descriptor
	ids := make([]string, 0, len(reqs))
	byID := make(map[string]kernel.ProviderFetchRequest, len(reqs))
	failures := map[string]any{}
	for _, r := range reqs {
		id := r.Ref.NativeID
		if err := validateDetailID(id); err != nil {
			failures[id] = p.annotate(err)
		} else if r.Projection.Empty() || !d.FetchableProjection.Has(r.Projection) {
			failures[id] = p.annotate(kernel.NewError(kernel.ErrUnsupported, "该对象不支持请求的读取内容"))
		} else if _, exists := byID[id]; !exists {
			ids = append(ids, id)
			byID[id] = r
		}
	}
	var out []kernel.Artifact
	if len(ids) > 0 {
		var args []string
		switch d.Source {
		case kernel.SourceMessages:
			// 只取指定 ID 的原始消息。+messages-mget 会额外展开话题回复，可能跨出调用者指定的范围。
			params := mustJSON(map[string]any{"message_ids": ids, "card_msg_content_type": "raw_card_content", "with_sender_name": true})
			args = []string{"api", "GET", "/open-apis/im/v1/messages/mget", "--params", params}
		case kernel.SourceMeetings:
			args = []string{"vc", "+detail", "--meeting-ids", strings.Join(ids, ",")}
		case kernel.SourceMinutes:
			args = minutesDetailArgs(strings.Join(ids, ","), byID[ids[0]].Projection)
		}
		data, env, err := p.call(ctx, args, reqs[0].Identity)
		if err != nil {
			// +detail 全部失败时仍可能带逐项错误。失败信封中的数据绝不能当成正文。
			if env.OK || d.Source == kernel.SourceMessages || len(env.Data) == 0 || json.Unmarshal(env.Data, &data) != nil {
				return nil, p.annotate(err)
			}
		}
		items, _, indexErr := indexDetails(d.Source, data)
		if indexErr != nil {
			if err != nil {
				return nil, p.annotate(err)
			}
			return nil, p.annotate(indexErr)
		}
		for _, id := range ids {
			item, itemErr := items.lookup(id, err)
			if itemErr != nil {
				failures[id] = p.annotate(itemErr)
				continue
			}
			a, parseErr := p.parseArtifact(byID[id], item, "")
			if parseErr != nil {
				failures[id] = p.annotate(parseErr)
			}
			if !a.Projection.Empty() {
				out = append(out, a)
			}
		}
	}
	if len(failures) == 0 {
		return out, nil
	}
	for _, r := range reqs {
		if failed, ok := failures[r.Ref.NativeID].(*kernel.ErrorDetail); ok {
			detail := *failed
			detail.Subtype, detail.Message = "partial_fetch", "部分对象读取失败，请查看逐项错误"
			detail.Details = map[string]any{"objects": failures}
			return out, &detail
		}
	}
	return out, kernel.NewError(kernel.ErrInternal, "无法匹配批量读取错误")
}
