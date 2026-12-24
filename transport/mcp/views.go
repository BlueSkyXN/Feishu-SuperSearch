package mcp

import (
	"encoding/json"
	"fmt"

	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/ask"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/research"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

// view 只控制 MCP 输出，不能改变检索范围、读取预算或写回的 Session。
type view string
type resultView map[string]any

func (v *view) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil || (name != "compact" && name != "full" && name != "debug") {
		return fmt.Errorf("view 请选择 compact、full 或 debug")
	}
	*v = view(name)
	return nil
}

func (v view) render(value any, err error) (any, error) {
	// 省略参数时保留原有响应，包括执行计划和事件。
	if err != nil || v == "" || v == "debug" {
		return value, err
	}
	switch r := value.(type) {
	case research.Result:
		return v.research(r), nil
	case ask.Result:
		return resultView{"research": v.research(r.Research), "answer": r.Answer, "answerer": r.Answerer, "partial": r.Partial, "warnings": r.Warnings}, nil
	}
	if v != "compact" {
		return value, nil
	}
	switch r := value.(type) {
	case kernel.SearchSnapshot:
		return resultView{"session_id": r.SessionID, "query": r.Query, "candidates": compactCandidates(r.Candidates), "sources": r.Sources, "continuations": r.Continuations, "partial": r.Partial, "stats": r.Stats}, nil
	case kernel.QuerySnapshot:
		return resultView{"session_id": r.SessionID, "source": r.Source, "candidates": compactCandidates(r.Candidates), "source_run": r.SourceRun, "continuation": r.Continuation}, nil
	case kernel.SessionSnapshot:
		artifacts := make([]map[string]any, 0, len(r.Artifacts))
		for _, a := range r.Artifacts {
			artifacts = append(artifacts, map[string]any{"ref": a.Ref, "projection": a.Projection})
		}
		return resultView{"id": r.ID, "expires_at": r.ExpiresAt, "candidates": compactCandidates(r.Candidates), "latest_search_candidate_ids": r.LatestSearchCandidateIDs, "artifacts": artifacts, "relations": r.Relations, "frontiers": r.Frontiers, "source_runs": r.SourceRuns}, nil
	}
	return value, nil
}

func (v view) research(r research.Result) resultView {
	out := resultView{"session_id": r.PlanResult.SessionID, "planner": r.Planner, "partial": r.PlanResult.Partial, "summary": r.Summary, "warnings": r.Warnings, "evidence_pack": r.EvidencePack}
	failures := map[string]*kernel.ErrorDetail{}
	for id, node := range r.PlanResult.Nodes {
		if node.Error != nil {
			failures[id] = node.Error
		}
	}
	if len(failures) > 0 {
		out["errors"] = failures
	}
	if v == "full" {
		out["candidate_pack"], out["artifact_pack"] = r.CandidatePack, r.ArtifactPack
	} else {
		out["sources"] = r.CandidatePack.Sources
		if len(r.ArtifactPack.RelatedReads) > 0 {
			out["related_reads"] = r.ArtifactPack.RelatedReads
		}
		if len(r.EvidencePack.Evidence) == 0 {
			out["candidates"] = compactCandidates(r.CandidatePack.Candidates)
		}
	}
	return out
}

func compactCandidates(items []kernel.Candidate) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, c := range items {
		ref := c.Ref
		if ref.URL == "" {
			ref.URL = c.URL
		}
		row := map[string]any{"ref": ref, "title": c.Title, "projection": c.Projection, "available_projection": c.AvailableProjection}
		if c.Snippet != "" {
			row["snippet"] = c.Snippet
		}
		if c.Container != nil {
			row["container"] = c.Container
		}
		if c.Timestamp != nil {
			row["timestamp"] = c.Timestamp
		}
		if len(c.Actors) > 0 {
			row["actors"] = c.Actors
		}
		if c.FusedScore != 0 {
			row["fused_score"] = c.FusedScore
		}
		out = append(out, row)
	}
	return out
}
