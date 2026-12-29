package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	budgetctl "github.com/BlueSkyXN/Feishu-SuperSearch/internal/budget"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/session"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

type fetchWork struct {
	index    int
	req      kernel.ProviderFetchRequest
	provider kernel.Provider
	key      string
	leader   bool
	complete func(kernel.Artifact, error)
	wait     func(context.Context) (kernel.Artifact, error)
}

func (e *Engine) Fetch(ctx context.Context, req kernel.FetchBatchRequest) (kernel.ArtifactBatch, error) {
	reusingSession := strings.TrimSpace(req.SessionID) != ""
	req.Identity = req.Identity.Normalized()
	req.Budget = req.Budget.WithDefaults()
	if len(req.Items) == 0 {
		return kernel.ArtifactBatch{}, &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, Message: "fetch items are required"}
	}
	for _, item := range req.Items {
		if err := item.Document.Validate(item.Projection); err != nil {
			return kernel.ArtifactBatch{}, kernel.NewError(kernel.ErrInvalidRequest, err.Error())
		}
	}
	rec, err := e.getOrCreateSession(ctx, req.SessionID, req.Identity)
	if err != nil {
		return kernel.ArtifactBatch{}, err
	}
	budget := budgetctl.ForRequest(ctx, req.Budget)
	callCtx, cancel := context.WithDeadline(ctx, budget.Deadline())
	defer cancel()
	ss := rec.Snapshot(false)
	items := e.prepareFetchItems(req, ss, reusingSession)
	results := make([]kernel.ArtifactResult, len(items))
	works := make([]fetchWork, 0, len(items))
	// fresh holds only what this request newly materialized from providers.
	// Cached artifacts read from the snapshot must not be written back below,
	// otherwise a slow request would overwrite the artifacts a concurrent
	// request already merged into the session.
	fresh := map[string]kernel.Artifact{}
	var artifactMu sync.Mutex
	for i, item := range items {
		ref := item.Ref
		if item.err != nil {
			results[i] = kernel.ArtifactResult{Ref: ref, Error: item.err}
			continue
		}
		missing := item.Projection
		if item.Document == nil {
			if existing, ok := snapshotArtifact(ss, ref.CanonicalID); ok {
				missing = item.Projection.Missing(existing.Projection)
				if missing.Empty() {
					results[i] = kernel.ArtifactResult{Ref: ref, Artifact: &existing, Cached: true}
					continue
				}
			}
		}
		p, perr := e.providerForRef(ref, kernel.OpFetch)
		if perr != nil {
			results[i] = kernel.ArtifactResult{Ref: ref, Error: kernel.DetailFromError(perr)}
			continue
		}
		if verr := validateProviderOperation(p, kernel.OpFetch, req.Identity); verr != nil {
			results[i] = kernel.ArtifactResult{Ref: ref, Error: kernel.DetailFromError(verr)}
			continue
		}
		if item.Document != nil && (!p.Descriptor().SupportsDocumentSelection || (ref.Kind != "" && ref.Kind != kernel.KindDocument)) {
			results[i] = kernel.ArtifactResult{Ref: ref, Error: kernel.NewError(kernel.ErrUnsupported, "当前对象或后端不支持文档局部读取")}
			continue
		}
		if ref.Source != "" && p.Descriptor().Source != ref.Source {
			results[i] = kernel.ArtifactResult{Ref: ref, Error: &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, ProviderID: p.Descriptor().ID, Source: ref.Source, Message: "object source does not match selected provider"}}
			continue
		}
		if ref.Kind != "" && !providerSupportsKind(p.Descriptor(), ref.Kind) {
			results[i] = kernel.ArtifactResult{Ref: ref, Error: &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, ProviderID: p.Descriptor().ID, Source: p.Descriptor().Source, Message: "object kind is not supported by selected provider"}}
			continue
		}
		if unsupported := missing &^ p.Descriptor().FetchableProjection; unsupported != 0 {
			results[i] = kernel.ArtifactResult{Ref: ref, Error: &kernel.ErrorDetail{Type: kernel.ErrUnsupported, ProviderID: p.Descriptor().ID, Source: p.Descriptor().Source, Message: "requested projection is not supported by provider", Details: map[string]any{"projection": unsupported.Strings()}}}
			continue
		}
		providerReq := kernel.ProviderFetchRequest{Ref: ref, Projection: missing, Document: item.Document, Identity: req.Identity, SessionID: rec.ID}
		key := fmt.Sprintf("%s|%s|%d|%s|%s|%s", ref.ScopeKey, ref.CanonicalID, missing, p.Descriptor().ID, p.Descriptor().Version, selectionKey(item.Document))
		leader, complete, wait := e.flights.Acquire(key)
		works = append(works, fetchWork{index: i, req: providerReq, provider: p, key: key, leader: leader, complete: complete, wait: wait})
	}

	apply := func(work fetchWork, artifact kernel.Artifact, fetchErr error, shared bool) {
		detail := kernel.DetailFromError(fetchErr)
		if detail != nil && (detail.Subtype != "partial_projection" || artifact.Projection.Empty()) {
			result := kernel.ArtifactResult{Ref: work.req.Ref, Error: detail, Shared: shared}
			// 增量读取只请求缺失部分。若这次没有产出，仍保留本次明确请求且已缓存的内容。
			if detail.Subtype == "missing_projection" {
				if cached, ok := snapshotArtifact(ss, work.req.Ref.CanonicalID); ok && cached.Projection.Any(items[work.index].Projection) {
					copy := *detail
					copy.Subtype = "partial_projection"
					result.Artifact, result.Cached, result.Error = &cached, true, &copy
				}
			}
			results[work.index] = result
			return
		}
		// 共享上游读取，但每个调用方按自己的剩余字节和截止时间接收结果。
		if !budget.AddBytes(encodedSize(artifact)) {
			results[work.index] = kernel.ArtifactResult{Ref: work.req.Ref, Error: &kernel.ErrorDetail{Type: kernel.ErrBudgetExhausted, ProviderID: work.provider.Descriptor().ID, Source: work.provider.Descriptor().Source, Message: "artifact exceeded byte budget"}, Shared: shared}
			return
		}
		artifact.Ref = mergeRef(work.req.Ref, artifact.Ref)
		relations := make([]kernel.Relation, 0, len(artifact.Relations))
		for _, relation := range artifact.Relations {
			relation.From = normalizeRelationRef(relation.From, artifact.Ref, req.Identity)
			relation.To = normalizeRelationRef(relation.To, kernel.ObjectRef{}, req.Identity)
			if relation.From.Validate() != nil || relation.To.Validate() != nil || validateRefIdentity(relation.From, req.Identity) != nil || validateRefIdentity(relation.To, req.Identity) != nil {
				results[work.index] = kernel.ArtifactResult{Ref: work.req.Ref, Error: &kernel.ErrorDetail{Type: kernel.ErrVersionIncompatible, Message: "provider returned an invalid relation reference"}, Shared: shared}
				return
			}
			relations = append(relations, relation)
		}
		artifact.Relations = mergeRelations(nil, relations)
		// 片段只属于这次读取。不能用缓存的全文补齐它，也不能把它写成已读全文。
		if work.req.Document != nil {
			results[work.index] = kernel.ArtifactResult{Ref: artifact.Ref, Artifact: &artifact, Shared: shared}
			return
		}
		// The response must cover everything this request asked for: merge in
		// what this request's earlier fetchers materialized (fresh) and what
		// was already cached when the request started (ss). fresh stays the
		// provider delta only, so the locked write-back below still merges
		// with the session's current artifact instead of overwriting it.
		artifactMu.Lock()
		if old, ok := fresh[artifact.Ref.CanonicalID]; ok {
			artifact = mergeArtifact(old, artifact)
		}
		fresh[artifact.Ref.CanonicalID] = artifact
		artifactMu.Unlock()
		if cached, ok := snapshotArtifact(ss, artifact.Ref.CanonicalID); ok {
			artifact = mergeArtifact(cached, artifact)
		}
		copy := artifact
		results[work.index] = kernel.ArtifactResult{Ref: artifact.Ref, Artifact: &copy, Error: detail, Shared: shared}
		e.addEvent(rec, kernel.EventArtifactUpsert, artifact.Ref.Source, map[string]any{"artifact": artifact, "shared": shared})
	}

	sem := make(chan struct{}, e.cfg.GlobalConcurrency)
	var wg sync.WaitGroup
	type batchKey struct {
		provider   kernel.ProviderID
		projection kernel.ProjectionSet
		single     bool
	}
	groups := map[batchKey][]fetchWork{}
	// 在分组和并发调度前保留请求中靠前的对象。各批仍需向共享账本原子预留实际预算。
	initial := budget.Snapshot()
	remaining := initial.MaxFetches - initial.FetchesUsed
	for _, work := range works {
		work := work
		if !work.leader {
			wg.Add(1)
			go func() {
				defer wg.Done()
				artifact, waitErr := work.wait(callCtx)
				apply(work, artifact, waitErr, true)
			}()
			continue
		}
		if remaining <= 0 {
			err := kernel.NewError(kernel.ErrBudgetExhausted, "fetch budget exhausted")
			work.complete(kernel.Artifact{}, err)
			apply(work, kernel.Artifact{}, err, false)
			continue
		}
		remaining--
		desc := work.provider.Descriptor()
		k := batchKey{provider: desc.ID, single: work.req.Document != nil || work.req.Projection.Any(desc.BatchLimits.SingleItemProjection)}
		if desc.BatchLimits.SameProjection {
			k.projection = work.req.Projection
		}
		groups[k] = append(groups[k], work)
	}

	for k, group := range groups {
		maxBatch := group[0].provider.Descriptor().BatchLimits.MaxFetchItems
		if k.single || maxBatch <= 0 {
			maxBatch = 1
		}
		for start := 0; start < len(group); start += maxBatch {
			end := start + maxBatch
			if end > len(group) {
				end = len(group)
			}
			chunk := append([]fetchWork(nil), group[start:end]...)
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				// 批次大于剩余读取预算时仍处理可以容纳的对象，并为其余对象逐项报错。
				reserved := reserveFetchBatch(budget, len(chunk))
				if reserved < len(chunk) {
					err := &kernel.ErrorDetail{Type: kernel.ErrBudgetExhausted, Message: "fetch budget exhausted"}
					for _, work := range chunk[reserved:] {
						work.complete(kernel.Artifact{}, err)
						apply(work, kernel.Artifact{}, err, false)
					}
					if reserved == 0 {
						return
					}
					chunk = chunk[:reserved]
				}
				fetcher, ok := chunk[0].provider.(kernel.Fetcher)
				if !ok {
					err := &kernel.ErrorDetail{Type: kernel.ErrUnsupported, Message: "provider does not implement fetch"}
					for _, work := range chunk {
						work.complete(kernel.Artifact{}, err)
						apply(work, kernel.Artifact{}, err, false)
					}
					return
				}
				reqs := make([]kernel.ProviderFetchRequest, len(chunk))
				for i := range chunk {
					reqs[i] = chunk[i].req
				}
				oneCtx, oneCancel := context.WithTimeout(callCtx, e.cfg.ProviderTimeout*2)
				artifacts, callErr := fetcher.Fetch(oneCtx, reqs)
				oneCancel()
				matched := matchBatchArtifacts(reqs, artifacts)
				for i, work := range chunk {
					artifact, ok := matched[i]
					itemErr := error(nil)
					if !ok {
						if callErr != nil {
							itemErr = fetchObjectError(callErr, work.req.Ref)
						} else {
							itemErr = &kernel.ErrorDetail{Type: kernel.ErrNotFound, ProviderID: work.provider.Descriptor().ID, Source: work.provider.Descriptor().Source, Message: "provider returned no artifact for requested object"}
						}
					} else if validationErr := validateFetchedArtifact(work.provider.Descriptor(), work.req, artifact, callErr); validationErr != nil {
						itemErr = validationErr
					}
					work.complete(artifact, itemErr)
					apply(work, artifact, itemErr, false)
				}
			}()
		}
	}
	wg.Wait()
	partial := false
	for _, r := range results {
		if r.Error != nil {
			partial = true
		}
	}
	state := budget.Snapshot()
	// Merge this request's fresh results into whatever the session holds right
	// now. Reading the live record under its lock (not the request-start
	// snapshot) keeps updates from a concurrent Fetch that finished earlier.
	rec.WithLock(func(r *session.Record) {
		artifactMu.Lock()
		defer artifactMu.Unlock()
		for id, a := range fresh {
			if current, ok := r.Artifacts[id]; ok {
				a = mergeArtifact(current, a)
			}
			r.Artifacts[id] = a
			r.Relations = mergeRelations(r.Relations, a.Relations)
		}
		if !reusingSession {
			for _, result := range results {
				if a := result.Artifact; a != nil && a.Document != nil {
					if _, exists := r.Candidates[a.Ref.CanonicalID]; exists {
						continue
					}
					r.Candidates[a.Ref.CanonicalID] = kernel.Candidate{Ref: a.Ref, Kind: a.Ref.Kind, Source: a.Ref.Source, AvailableProjection: kernel.ProjectionStructure | kernel.ProjectionContent}
				}
			}
		}
		r.Budget = state
	})
	batch := kernel.ArtifactBatch{SessionID: rec.ID, Items: results, Partial: partial, Budget: state}
	if err := e.sessions.Save(ctx, rec); err != nil {
		return batch, sessionPersistenceError(err, "save_fetch")
	}
	if partial && len(works) == 0 {
		for _, result := range results {
			if result.Artifact != nil {
				return batch, nil
			}
		}
		if len(results) == 1 && results[0].Error != nil {
			return batch, results[0].Error
		}
		return batch, &kernel.ErrorDetail{Type: kernel.ErrUnsupported, Message: "no fetch item could be executed"}
	}
	return batch, nil
}

func reserveFetchBatch(budget budgetctl.Account, count int) int {
	for count > 0 {
		if budget.Reserve(kernel.CostEstimate{Calls: 1, Fetches: count}) {
			return count
		}
		state := budget.Snapshot()
		remaining := state.MaxFetches - state.FetchesUsed
		if remaining >= count {
			break // 调用次数或时间预算已耗尽。
		}
		count = remaining
	}
	return 0
}

func selectionKey(selection *kernel.DocumentSelection) string {
	if selection == nil {
		return ""
	}
	b, _ := json.Marshal(selection)
	return string(b)
}

// snapshotArtifact finds an artifact in an immutable session snapshot. The
// returned value may still share map/slice backing arrays with the snapshot,
// so callers must not mutate it in place.
func snapshotArtifact(ss kernel.SessionSnapshot, canonicalID string) (kernel.Artifact, bool) {
	for _, a := range ss.Artifacts {
		if a.Ref.CanonicalID == canonicalID {
			return a, true
		}
	}
	return kernel.Artifact{}, false
}

type sessionRefIndex struct {
	canonical map[string]kernel.ObjectRef
	native    map[string][]kernel.ObjectRef
}

func indexSessionRefs(snapshot kernel.SessionSnapshot) sessionRefIndex {
	index := sessionRefIndex{canonical: make(map[string]kernel.ObjectRef), native: make(map[string][]kernel.ObjectRef)}
	add := func(ref kernel.ObjectRef) {
		if ref.CanonicalID != "" {
			if _, exists := index.canonical[ref.CanonicalID]; !exists {
				index.canonical[ref.CanonicalID] = ref
			}
		}
		if ref.NativeID != "" {
			index.native[ref.NativeID] = append(index.native[ref.NativeID], ref)
		}
	}
	identity := kernel.Identity{ScopeKey: snapshot.ScopeKey}.Normalized()
	for _, candidate := range snapshot.Candidates {
		add(candidate.Ref)
	}
	for _, artifact := range snapshot.Artifacts {
		add(artifact.Ref)
		// Older snapshots may contain relations only inside Artifact.
		for _, relation := range artifact.Relations {
			for _, ref := range []kernel.ObjectRef{normalizeRelationRef(relation.From, artifact.Ref, identity), normalizeRelationRef(relation.To, kernel.ObjectRef{}, identity)} {
				if ref.Validate() == nil && validateRefIdentity(ref, identity) == nil {
					add(ref)
				}
			}
		}
	}
	for _, relation := range snapshot.Relations {
		add(relation.From)
		add(relation.To)
	}
	return index
}

func (index sessionRefIndex) lookup(requested kernel.ObjectRef) (kernel.ObjectRef, bool) {
	if requested.CanonicalID != "" {
		ref, ok := index.canonical[requested.CanonicalID]
		return ref, ok
	}
	for _, known := range index.native[requested.NativeID] {
		if (requested.Source == "" || requested.Source == known.Source) &&
			(requested.Kind == "" || requested.Kind == known.Kind) {
			return known, true
		}
	}
	return kernel.ObjectRef{}, false
}

func validateRefIdentity(ref kernel.ObjectRef, identity kernel.Identity) error {
	identity = identity.Normalized()
	if ref.ScopeKey != "" && ref.ScopeKey != identity.ScopeKey {
		return &kernel.ErrorDetail{Type: kernel.ErrIdentityRequired, Message: "object belongs to a different identity scope"}
	}
	if strings.HasPrefix(ref.CanonicalID, "feishu:") {
		parts := strings.SplitN(ref.CanonicalID, ":", 4)
		if len(parts) != 4 || parts[1] == "" || parts[2] == "" || parts[3] == "" {
			return &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, Message: "malformed Feishu canonical_id"}
		}
		if parts[1] != identity.ScopeKey {
			return &kernel.ErrorDetail{Type: kernel.ErrIdentityRequired, Message: "canonical object belongs to a different identity scope"}
		}
		if ref.Kind != "" && string(ref.Kind) != parts[2] {
			return &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, Message: "canonical_id kind does not match object ref"}
		}
		if ref.NativeID != "" && ref.NativeID != parts[3] {
			return &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, Message: "canonical_id native id does not match object ref"}
		}
	}
	return nil
}

func providerSupportsKind(descriptor kernel.ProviderDescriptor, kind kernel.ObjectKind) bool {
	if len(descriptor.ObjectKinds) == 0 {
		return true
	}
	for _, supported := range descriptor.ObjectKinds {
		if supported == kind {
			return true
		}
	}
	return false
}

func validateFetchedArtifact(descriptor kernel.ProviderDescriptor, request kernel.ProviderFetchRequest, artifact kernel.Artifact, callErr error) error {
	if selectionKey(request.Document) != selectionKey(artifact.Document) {
		return &kernel.ErrorDetail{Type: kernel.ErrVersionIncompatible, ProviderID: descriptor.ID, Source: descriptor.Source, Message: "文档返回范围与请求不一致"}
	}
	allowed := descriptor.ReturnedProjection | descriptor.FetchableProjection
	if artifact.Projection.Empty() || artifact.Projection&^allowed != 0 {
		return &kernel.ErrorDetail{Type: kernel.ErrVersionIncompatible, ProviderID: descriptor.ID, Source: descriptor.Source, Message: "provider returned an invalid artifact projection"}
	}
	if !artifact.Projection.Has(request.Projection) {
		// 仅接收 Provider 明确标注的部分结果。无标注的缺项仍按契约错误处理。
		if request.Document == nil && artifact.Projection.Any(request.Projection) && callErr != nil {
			if detail := kernel.DetailFromError(fetchObjectError(callErr, request.Ref)); detail != nil && detail.Subtype == "partial_projection" && detail.Type == kernel.ErrVersionIncompatible {
				return detail
			}
		}
		return &kernel.ErrorDetail{Type: kernel.ErrVersionIncompatible, ProviderID: descriptor.ID, Source: descriptor.Source, Message: "provider did not materialize the requested projection", Details: map[string]any{"missing_projection": request.Projection.Missing(artifact.Projection).Strings()}}
	}
	return nil
}

// matchBatchArtifacts maps provider output to requests without assuming that a
// batch-capable provider preserves order. Index order is used only as a final
// fallback for adapters that do preserve it but omit identifiers.
func matchBatchArtifacts(reqs []kernel.ProviderFetchRequest, artifacts []kernel.Artifact) map[int]kernel.Artifact {
	out := map[int]kernel.Artifact{}
	used := make([]bool, len(artifacts))
	for i, req := range reqs {
		for j, artifact := range artifacts {
			if used[j] {
				continue
			}
			if req.Ref.CanonicalID != "" && artifact.Ref.CanonicalID == req.Ref.CanonicalID ||
				req.Ref.NativeID != "" && artifact.Ref.NativeID == req.Ref.NativeID {
				out[i] = artifact
				used[j] = true
				break
			}
		}
	}
	for i := range reqs {
		if _, ok := out[i]; ok {
			continue
		}
		if i < len(artifacts) && !used[i] && artifacts[i].Ref.NativeID == "" && artifacts[i].Ref.CanonicalID == "" {
			out[i] = artifacts[i]
			used[i] = true
		}
	}
	return out
}

type preparedFetchItem struct {
	kernel.FetchRequest
	err *kernel.ErrorDetail
}

// 先校验引用并解析已有会话，再为首次读取补齐 canonical_id，按对象和文档范围合并投影。
// 校验失败的引用单独保留，不能借用另一个引用的身份或缓存结果。
func (e *Engine) prepareFetchItems(req kernel.FetchBatchRequest, snapshot kernel.SessionSnapshot, reusingSession bool) []preparedFetchItem {
	var refs sessionRefIndex
	if reusingSession {
		refs = indexSessionRefs(snapshot)
	}
	type fetchKey struct {
		id, selection string
		source        kernel.SourceID
	}
	positions := make(map[fetchKey]int, len(req.Items))
	out := make([]preparedFetchItem, 0, len(req.Items))
	for _, request := range req.Items {
		item := preparedFetchItem{FetchRequest: request}
		if item.Projection.Empty() {
			item.err = kernel.NewError(kernel.ErrInvalidRequest, "fetch projection is required")
		} else if err := item.Ref.Validate(); err != nil {
			item.err = kernel.NewError(kernel.ErrInvalidRequest, err.Error())
		} else if err := validateRefIdentity(item.Ref, req.Identity); err != nil {
			item.err = kernel.DetailFromError(err)
		} else if reusingSession {
			if known, ok := refs.lookup(item.Ref); !ok {
				item.err = kernel.NewError(kernel.ErrInvalidRequest, "fetch ref is not present in the selected session")
			} else if err := validateRefIdentity(known, req.Identity); err != nil {
				item.err = kernel.DetailFromError(err)
			} else {
				item.Ref = known
			}
		}
		if item.err != nil {
			out = append(out, item)
			continue
		}
		item.Ref = e.completeFetchRef(item.Ref, req.Identity.ScopeKey)
		key := fetchKey{id: item.Ref.CanonicalID, selection: selectionKey(item.Document)}
		pos, found := positions[key]
		// 引用可省略来源。两个明确且冲突的来源要分别归并、分别校验。
		if found && item.Ref.Source != "" && out[pos].Ref.Source != "" && out[pos].Ref.Source != item.Ref.Source {
			key.source = item.Ref.Source
			pos, found = positions[key]
		}
		if found {
			out[pos].Ref = mergeRef(out[pos].Ref, item.Ref)
			out[pos].Projection |= item.Projection
			continue
		}
		positions[key] = len(out)
		out = append(out, item)
	}
	return out
}

func (e *Engine) completeFetchRef(ref kernel.ObjectRef, scope string) kernel.ObjectRef {
	ref.ScopeKey = scope
	if ref.CanonicalID != "" || ref.NativeID == "" {
		return ref
	}
	// CLI 的 --kind 可省略。只有后端明确声明唯一对象类型时才能按来源补齐。
	if ref.Kind == "" {
		if p, err := e.providerForRef(ref, kernel.OpFetch); err == nil {
			if kinds := p.Descriptor().ObjectKinds; len(kinds) == 1 {
				ref.Kind = kinds[0]
			}
		}
	}
	ref.CanonicalID = kernel.BuildCanonicalID(scope, ref.Kind, ref.NativeID)
	return ref
}

func (e *Engine) providerForRef(ref kernel.ObjectRef, op kernel.Operation) (kernel.Provider, error) {
	// A deliberately configured operation route has highest precedence.
	if ref.Source != "" {
		if p, ok := e.registry.ExplicitOperationRoute(ref.Source, op); ok {
			return p, nil
		}
	}
	// Otherwise preserve the provider that produced the reference when it can
	// perform the requested operation.
	if ref.ProviderID != "" {
		if p, ok := e.registry.AvailableByID(ref.ProviderID); ok && p.Descriptor().Operations[op] {
			return p, nil
		}
	}
	if ref.Source != "" {
		if p, ok := e.registry.ForOperation(ref.Source, op); ok {
			return p, nil
		}
	}
	return nil, &kernel.ErrorDetail{Type: kernel.ErrUnsupported, Message: "cannot determine provider for object operation", Details: map[string]any{"canonical_id": ref.CanonicalID, "source": ref.Source, "provider_id": ref.ProviderID, "operation": op}}
}
func mergeRef(a, b kernel.ObjectRef) kernel.ObjectRef {
	out := a
	if out.Platform == "" {
		out.Platform = b.Platform
	}
	if out.ScopeKey == "" {
		out.ScopeKey = b.ScopeKey
	}
	if out.Kind == "" {
		out.Kind = b.Kind
	}
	if out.NativeID == "" {
		out.NativeID = b.NativeID
	}
	if out.CanonicalID == "" {
		out.CanonicalID = b.CanonicalID
	}
	if out.ProviderID == "" {
		out.ProviderID = b.ProviderID
	}
	if out.Source == "" {
		out.Source = b.Source
	}
	if out.URL == "" {
		out.URL = b.URL
	}
	return out
}
func mergeArtifact(a, b kernel.Artifact) kernel.Artifact {
	out := a
	out.Ref = mergeRef(out.Ref, b.Ref)
	out.Projection |= b.Projection
	// Allocate a new map: a.Metadata may be shared with a live session record
	// or an immutable snapshot, and merging must never mutate those in place.
	// No capacity hint: metadata sizes derive from provider responses, and
	// the map grows on demand under the session byte budget.
	out.Metadata = map[string]any{}
	for k, v := range a.Metadata {
		out.Metadata[k] = v
	}
	for k, v := range b.Metadata {
		out.Metadata[k] = v
	}
	out.Chunks = mergeChunks(out.Chunks, b.Chunks)
	if b.Summary != nil {
		// 摘要与章节属于不同投影，分两次读取时不能互相覆盖。
		summary := *b.Summary
		if a.Summary != nil {
			if !b.Projection.Has(kernel.ProjectionSummary) {
				summary.Text, summary.Todos = a.Summary.Text, a.Summary.Todos
			}
			if !b.Projection.Has(kernel.ProjectionStructure) {
				summary.Chapters, summary.Keywords = a.Summary.Chapters, a.Summary.Keywords
			}
		}
		out.Summary = &summary
	}
	out.Relations = mergeRelations(out.Relations, b.Relations)
	out.Attachments = mergeAttachments(out.Attachments, b.Attachments)
	if b.Version != "" {
		out.Version = b.Version
	}
	out.Provenance = b.Provenance
	return out
}
func mergeChunks(a, b []kernel.ContentChunk) []kernel.ContentChunk {
	seen := map[string]bool{}
	out := []kernel.ContentChunk{}
	for _, x := range append(append([]kernel.ContentChunk{}, a...), b...) {
		k := x.ID
		if k == "" {
			k = x.Kind + "|" + x.Text
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, x)
		}
	}
	return out
}
func mergeRelations(a, b []kernel.Relation) []kernel.Relation {
	seen := map[string]bool{}
	out := []kernel.Relation{}
	for _, x := range append(append([]kernel.Relation{}, a...), b...) {
		k := x.Type + "|" + x.From.CanonicalID + "|" + x.To.CanonicalID
		if !seen[k] {
			seen[k] = true
			out = append(out, x)
		}
	}
	return out
}
func mergeAttachments(a, b []kernel.Attachment) []kernel.Attachment {
	seen := map[string]bool{}
	out := []kernel.Attachment{}
	for _, x := range append(append([]kernel.Attachment{}, a...), b...) {
		k := x.ID
		if k == "" {
			k = x.Name + "|" + x.URL
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, x)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
