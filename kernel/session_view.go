package kernel

import "time"

// SessionSummary 只包含历史列表所需字段。候选数以最近一次搜索为准，已读数覆盖整个会话。
type SessionSummary struct {
	ID             string    `json:"id"`
	CreatedAt      time.Time `json:"created_at"`
	ExpiresAt      time.Time `json:"expires_at"`
	Query          string    `json:"query"`
	CandidateCount int       `json:"candidate_count"`
	ArtifactCount  int       `json:"artifact_count"`
}

// SessionOverview 用最近一次搜索的候选、来源状态和游标恢复工作台。
type SessionOverview struct {
	SessionSummary
	Candidates []Candidate               `json:"candidates"`
	Frontiers  map[SourceID]Continuation `json:"frontiers"`
	SourceRuns []SourceRun               `json:"source_runs"`
}
