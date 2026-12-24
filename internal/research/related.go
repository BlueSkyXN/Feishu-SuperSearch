package research

import (
	"context"
	"fmt"
	"slices"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
	"github.com/BlueSkyXN/Feishu-SuperSearch/synthesis"
)

const MaxRelatedReads = 5

// 只允许由已读会议或消息指向的证据来源。群、联系人、附件和表格不能自动展开。
func relatedProjection(root kernel.ObjectRef, relation kernel.Relation) kernel.ProjectionSet {
	to := relation.To
	if root.CanonicalID == "" || relation.From.CanonicalID != root.CanonicalID || to.CanonicalID == "" || to.NativeID == "" || to.ScopeKey != root.ScopeKey {
		return 0
	}
	switch relation.Type {
	case "meeting.has_minute":
		if root.Source == kernel.SourceMeetings && root.Kind == kernel.KindMeeting && to.Source == kernel.SourceMinutes && to.Kind == kernel.KindMinute {
			return kernel.ProjectionSummary
		}
	case "message.links_to_document":
		if root.Source == kernel.SourceMessages && root.Kind == kernel.KindMessage && to.Source == kernel.SourceDocs && to.Kind == kernel.KindDocument {
			return kernel.ProjectionContent
		}
	}
	return 0
}

// 只从本轮已选对象收集一次关系，不遍历会话历史，也不递归处理补读所得的关系。
func (s Service) fetchRelated(ctx context.Context, req Request, candidates []kernel.Candidate, pack *synthesis.ArtifactPack, emit Observer) ([]string, bool) {
	matched := make(map[string]kernel.ProjectionSet, len(candidates))
	for _, c := range candidates {
		matched[c.Ref.CanonicalID] = c.AvailableProjection
	}
	seen := make(map[string]bool, len(pack.Artifacts))
	for _, a := range pack.Artifacts {
		seen[a.Ref.CanonicalID] = true
	}
	allowed := func(source kernel.SourceID) bool {
		return len(req.Sources) == 0 || slices.Contains(req.Sources, source)
	}
	filtered := req.Filters.Usage() != nil
	skippedByFilter := false
	var items []kernel.FetchRequest
collect:
	for _, a := range pack.Artifacts {
		if !allowed(a.Ref.Source) {
			continue
		}
		for _, rel := range a.Relations {
			to := rel.To
			projection := relatedProjection(a.Ref, rel)
			if projection.Empty() || seen[to.CanonicalID] || !allowed(to.Source) {
				continue
			}
			available, found := matched[to.CanonicalID]
			if filtered && !found {
				skippedByFilter = true
				continue
			}
			if found && !available.Has(projection) {
				continue
			}
			seen[to.CanonicalID] = true
			items = append(items, kernel.FetchRequest{Ref: to, Projection: projection})
			pack.RelatedReads = append(pack.RelatedReads, synthesis.RelatedRead{FromID: a.Ref.CanonicalID, Relation: rel.Type, ToID: to.CanonicalID})
			if len(items) == req.FetchRelated {
				break collect
			}
		}
	}
	var warnings []string
	if skippedByFilter {
		warnings = append(warnings, "已限定搜索条件，跳过了未出现在本轮候选中的关联对象。")
	}
	if len(items) == 0 {
		return warnings, false
	}
	emit(progressEvent(PhaseRelated, fmt.Sprintf("正在补读 %d 个关联对象", len(items))))
	batch, err := s.Kernel.Fetch(ctx, kernel.FetchBatchRequest{SessionID: pack.SessionID, Identity: req.Identity, Items: items, Budget: req.Budget})
	byID := make(map[string]kernel.ArtifactResult, len(batch.Items))
	for _, item := range batch.Items {
		byID[item.Ref.CanonicalID] = item
	}
	partial := batch.Partial || err != nil
	for i := range pack.RelatedReads {
		read := &pack.RelatedReads[i]
		item := byID[read.ToID]
		read.Cached, read.Error = item.Cached, item.Error
		if item.Artifact != nil {
			pack.Artifacts = append(pack.Artifacts, relatedArtifact(*item.Artifact, items[i].Projection))
		} else if read.Error == nil {
			if err != nil {
				read.Error = kernel.DetailFromError(err)
			} else {
				read.Error = kernel.NewError(kernel.ErrNotFound, "未返回指定关联对象")
			}
		}
		if read.Error != nil {
			partial = true
			reason := read.Error.Message
			switch read.Error.Type {
			case kernel.ErrBudgetExhausted:
				reason = "检索预算已用完，可减少初次读取数量或调整预算后重试"
			case kernel.ErrMissingScope:
				reason = "当前身份缺少所需的读取权限"
			case kernel.ErrDeadlineExceeded:
				reason = "检索超时，可减少读取数量后重试"
			}
			warnings = append(warnings, fmt.Sprintf("补读 %s 失败：%s", read.ToID, reason))
		}
	}
	if err != nil && len(batch.Items) > 0 && !batch.Partial {
		warnings = append(warnings, "关联补读未完整保存："+err.Error())
	}
	return warnings, partial
}

// Fetch 可能合并会话中已缓存的全文。补读只把本次请求的内容交给证据提取和问答。
func relatedArtifact(a kernel.Artifact, projection kernel.ProjectionSet) kernel.Artifact {
	out := kernel.Artifact{Ref: a.Ref, Projection: a.Projection & projection, Version: a.Version, Provenance: a.Provenance}
	out.Provenance.RawRef = nil
	switch projection {
	case kernel.ProjectionSummary:
		if a.Summary != nil {
			out.Summary = &kernel.NativeSummary{Text: a.Summary.Text, Todos: a.Summary.Todos}
		}
	case kernel.ProjectionContent:
		out.Chunks = a.Chunks
	}
	return out
}
