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
		var listKey, idKey string
		switch d.Source {
		case kernel.SourceMessages:
			// 只取指定 ID 的原始消息。+messages-mget 会额外展开话题回复，可能跨出调用者指定的范围。
			params := mustJSON(map[string]any{"message_ids": ids, "card_msg_content_type": "raw_card_content", "with_sender_name": true})
			args = []string{"api", "GET", "/open-apis/im/v1/messages/mget", "--params", params}
			listKey, idKey = "items", "message_id"
		case kernel.SourceMeetings:
			args = []string{"vc", "+detail", "--meeting-ids", strings.Join(ids, ",")}
			listKey, idKey = "meetings", "meeting_id"
		case kernel.SourceMinutes:
			args = minutesDetailArgs(strings.Join(ids, ","), byID[ids[0]].Projection)
			listKey, idKey = "minutes", "minute_token"
		}
		data, env, err := p.call(ctx, args, reqs[0].Identity)
		if err != nil {
			// +detail 全部失败时仍可能带逐项错误。失败信封中的数据绝不能当成正文。
			if env.OK || d.Source == kernel.SourceMessages || len(env.Data) == 0 || json.Unmarshal(env.Data, &data) != nil {
				return nil, p.annotate(err)
			}
		}
		root := asMap(data)
		if nested, ok := root["data"].(map[string]any); ok {
			root = nested
		}
		rows, ok := root[listKey].([]any)
		if !ok {
			if err != nil {
				return nil, p.annotate(err)
			}
			return nil, p.annotate(kernel.NewError(kernel.ErrVersionIncompatible, "批量详情响应缺少 "+listKey+" 数组"))
		}
		// 只按响应顶层的对象 ID 配对。不能用数组下标，也不能使用转发或引用消息里的 ID。
		items := map[string]map[string]any{}
		for _, raw := range rows {
			item, _ := raw.(map[string]any)
			id, _ := item[idKey].(string)
			if _, requested := byID[id]; !requested {
				continue
			}
			if _, duplicate := items[id]; duplicate {
				failures[id] = p.annotate(kernel.NewError(kernel.ErrVersionIncompatible, "批量响应包含重复对象 ID"))
				continue
			}
			items[id] = item
		}
		for _, id := range ids {
			if failures[id] != nil {
				continue
			}
			item := items[id]
			reason, _ := item["error"].(string)
			switch {
			case reason != "":
				failures[id] = p.annotate(mapCLIError(&CLIError{Message: reason}, 1))
			case err != nil:
				failures[id] = p.annotate(err)
			case item == nil:
				failures[id] = p.annotate(kernel.NewError(kernel.ErrNotFound, "批量详情未返回该对象"))
			case item["status"] == "processing":
				failures[id] = p.annotate(&kernel.ErrorDetail{Type: kernel.ErrUpstreamTransient, Retryable: true, Message: "妙记仍在生成，请稍后重试"})
			default:
				a, parseErr := p.parseArtifact(byID[id], item, "")
				if parseErr != nil {
					failures[id] = p.annotate(parseErr)
				} else {
					out = append(out, a)
				}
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
