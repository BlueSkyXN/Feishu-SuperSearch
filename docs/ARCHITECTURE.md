# SuperFeishuSearch Architecture

## 1. 模块边界

```text
CLI / HTTP / MCP / Web / Client SDK / SKILL
                       │
                       ▼
       Planner / Research / Rerank / Ask
      rules / fixed / command / optional AI
                       │
           SearchRequest / RetrievalPlan
                       ▼
┌────────────────────────────────────────────┐
│              Retrieval Kernel              │
│ Search / Query / Fetch / Expand / Continue │
│ Session / Projection / Budget / Plan Exec  │
│ Canonicalize / Dedup / Fusion / Pagination │
└───────────────────┬────────────────────────┘
                    │ Provider Ports
        ┌───────────┼────────────┬───────────┐
        ▼           ▼            ▼           ▼
    lark-cli    direct OAPI     mock      exec/replay
```

依赖方向：

```text
transport / planner / synthesis / client
                  ↓
               kernel
                  ↑
adapter / provider / internal engine
```

`kernel` 不依赖 Cobra、HTTP handler、MCP、LLM SDK、`os/exec`、SQLite 或具体飞书 SDK。外部策略只能通过结构化请求或 `retrieval-plan/v1` 控制内核。

## 2. 核心对象

| 对象 | 含义 |
|---|---|
| `ObjectRef` | 稳定引用；包含 scope、kind、native ID、canonical ID、provider/source |
| `Candidate` | 轻量搜索命中；带域内排名、融合分数、Projection 与 provenance |
| `Artifact` | Fetch 后的正文块、原生摘要、元数据、关系、附件 |
| `Relation` | `from → type → to` 的有向关系 |
| `RetrievalSession` | 候选、Artifact、cursor、来源运行状态、预算、事件 |
| `RetrievalPlan` | 版本化、有界、可校验的 DAG |

Candidate 与 Artifact 分离，支持 Late Materialization：先广召回 ID/摘要，只有被选择的对象才补正文。

## 3. Provider Registry 与路由

Registry 同时支持：

1. 每个来源的默认 Provider；
2. `source + operation` 的显式 Provider 路由；
3. `ObjectRef.ProviderID` 指定的来源保持性；
4. 同来源多个实现的 fallback。

选择优先级：

```text
显式 source/operation route
→ ObjectRef.ProviderID（Fetch/Expand）
→ 该来源默认 preferred Provider
→ 该来源其他兼容 Provider
```

示例：

```text
docs/search → openapi.docs
docs/fetch  → larkcli.docs
```

启动时并发执行 capability handshake。只有 `unsupported` 或 `version_incompatible` 会在操作开始前跳过首选实现并选择已验证备用实现；`missing_scope` 和 `identity_required` 不自动 fallback，避免掩盖真实权限错误。Hybrid 不注册 Mock。

## 4. Search 流水线

```text
Validate / Defaults
→ Resolve enabled sources and providers
→ Compile provider-specific request
→ Concurrent first-page fan-out
→ Normalize / Canonicalize
→ Exact dedup / provenance merge
→ Weighted RRF
→ Source quota / Top-K
→ Adaptive second-stage pagination
→ Persist session/frontiers
→ SearchSnapshot
```

`SearchRequest.Query` 是原始全局查询；`SourceQueries` 只覆盖特定来源的上游 query。融合排序仍可使用原始问题，避免为某个 API 截短后丢失用户意图。

每个来源拥有独立：

- timeout；
- cursor；
- page count；
- status/error；
- provider identity；
- call/byte budget。

单个来源失败不会取消其他来源。

## 5. Fusion

默认 Weighted RRF：

```text
rrf(candidate) = Σ weight(source) / (k0 + source_rank)
```

随后叠加有限、确定性的 lexical/recency/multi-source 信号。原生 score 只保留在 provenance，不作为跨来源可比较值。

一次排序中的所有候选共用同一个时间参考，完整候选集与 Top-K 也使用同一时刻。同分时按 Canonical ID 排序；算法测试可以通过内部 `fusion.Config.ReferenceTime` 固定时间参考。

去重优先：

```text
canonical ID
→ native ID + kind + scope
→ normalized URL/token
→ stable content fallback
```

同对象从多个来源被发现时合并 `DiscoveredBy`，并保留完整 provenance。

## 6. Pagination

- `none`：只取第一页；
- `fixed`：按 `max_pages_per_source` 固定继续；
- `adaptive`：首轮后仅继续有 cursor、仍可贡献 Top-K 的来源。

所有策略受共享 `SearchBudget` 约束。`Continue` 复用 session 中的 provider cursor，不重跑第一页。

后续页面失败（含调用预算耗尽、上游错误、超时）时：已取得的候选保留，来源状态记为 `partial` 并保留具体错误；未执行或失败的页面不计入 `pages_fetched`，游标停留在最后一个成功页，因此 Continue 会从失败页重试而不会跳过数据。成功重试后清除该分页错误。候选页面成功、部分详情补全失败时，该页正常计数和推进游标，来源保持 `partial` 与 `partial_enrichment`；后续页面成功仍保留先前未恢复的补全缺失。来源状态表达累计结果：没有未恢复错误时，末页为空但此前已有命中仍为 `ok`，全程无命中才为 `empty`。

一页搜索或结构化查询结果超过剩余字节预算时，丢弃该页，不把它交给后续读取、事件或 Session。已经接收的页面及最后一个成功游标仍然可用。

## 7. Fetch 流水线

```text
Canonicalize refs
→ Merge duplicate object/projection requests
→ Resolve cached Projection from Session
→ Subtract already materialized Projection
→ Choose Provider per object/operation
→ Group by Provider and MaxFetchItems
→ Bounded concurrent batches
→ Context-aware singleflight
→ Normalize / Merge Artifact
→ Add bytes/fetches to shared budget
→ Persist session
```

singleflight key 包含：

```text
provider ID + provider version + identity scope + canonical object + projection + document selection
```

不同文档片段独立读取，不从全文缓存取值，也不覆盖全文。相同对象、投影和范围的并发请求仍可共享一次在途调用。按 `same_projection` 将读取开关相同的请求分组，命中 `single_item_projection` 的对象单独执行。

Provider 可以用 `partial_projection` 显式标记部分可用的对象。Engine 仍校验对象归属、已声明的投影和字节预算，缓存实际取得的部分，后续只读缺项。妙记的 `summary` 含摘要与待办，`structure` 含章节和关键词，`content` 表示逐字稿。三者分别合并。读取计划同时保留可用内容和逐项错误，Research 用现有内容提取证据并提示缺项。

共享在途请求时，发起方只调用一次 Provider。各调用方按自己的剩余字节预算接收结果，较小的预算不会影响其他调用方。计划中的 `map_fetch` 和重排后的补读都按可读的不同对象计数。

## 8. Expand

Expand 使用有界 BFS：

```text
frontier[depth=0]
→ provider Expand
→ relation type filter
→ normalize relation refs
→ visited set
→ next frontier
```

程序上限 `max_depth=2`，并受 `max_expanded_nodes`、call/byte/deadline 约束。Expand 与 Fetch 得到的关系在持锁写回时合入 Session 当前集合，保留并发调用取得的关系。Fetch 返回的合法关系目标可以直接用于后续 Fetch/Expand；历史快照仅有 Artifact 内嵌关系时也可识别。执行图和业务关系图保持分离。

## 9. RetrievalPlan Executor

支持节点：

```text
resolve search query fetch expand merge dedup rank limit project map_fetch
```

执行器包含：

- DAG 与 cycle 校验；
- 200 节点上限；
- `PLANNED/BLOCKED/READY/RUNNING/...` 状态机；
- ready max-heap；
- retry min-heap；
- 有限指数退避；
- 整个 DAG 共享的原子预算账本；
- 部分依赖容忍与 optional node；
- NDJSON/SSE event stream。

Plan 不允许任意 shell、动态代码、无界 `while` 或内嵌模型节点。LLM 只能在内核外生成一份受 Schema 约束的 Plan。

## 10. Session

Session 保存：

```text
scope_key
original SearchRequest
Candidates / Artifacts / Relations
Provider frontiers/cursors
SourceRuns
BudgetState
RetrievalEvents
```

存储实现：

- Memory Store；
- SQLite Store（默认），纯 Go、WAL、事务 schema migration、TTL、并发与重启恢复；
- JSON File Store，作为 v1 配置兼容和迁移来源；
- `migrate sessions` 幂等导入，不删除源文件。

复用 Session 时必须匹配 identity `ScopeKey`。

Session 是只增的检索工作区：Search、Query、Fetch、Expand 写入的候选、Artifact 和关系只增不删，同一计划里的多个 search 节点因此可以共用一个 Session。请求、来源游标和来源运行状态属于最近一次 Search，`Continue` 继续的是最近一次 Search；快照中的 `latest_search_candidate_ids` 记录该次搜索的候选归属（`null` 表示旧快照的归属未知、按全部候选回退；`[]` 表示该次搜索明确无结果），`Continue` 只排序和返回这一范围，更早搜索的候选仍留在 Session 里供 Fetch/Expand 使用。并发 Fetch 同一对象时，写回按 Session 当前 Artifact 合并，后完成的请求不会覆盖先完成者已保存的 projection；部分命中缓存时响应包含请求的全部 Projection，Provider 仍只读取缺失部分。无后续页的 Continue 按当前搜索的排序、limit 和配额重放结果并保留 partial 状态。

同一进程内并行 Search 以最后完成的一次作为当前搜索；请求、候选归属、游标、来源状态与预算一次性更新。Continue 若在执行期间遇到另一轮 Search 或 Continue 已更新分页状态，保留新发现的历史对象并返回 `invalid_request`（`subtype=search_state_changed`），调用者应重新读取 Session 后再续查。用于检测交错的版本号只存于进程内，SQLite 和 JSON 快照格式保持兼容。

结构化 Query 的分页信息由 `QuerySnapshot.continuation` 返回，下次 Query 将该游标填入 `cursor`。Query 将新候选加入工作区，但不改变已有 Search 的分页、来源状态、预算和已保存候选的名次；与 Search 重合的对象仍在 QuerySnapshot 中返回本次 Query 的完整结果。

## 11. Adapter

### lark-cli

- `exec.CommandContext`；
- 参数数组，不使用 shell；
- profile/as/format 明确传递；
- stdout/stderr 上限；
- envelope/raw JSON 兼容；
- 错误分类为 scope、identity、rate limit、transient、permanent、parse、deadline。

### direct OpenAPI

当前直接实现 docs Search/Fetch、messages Search/Fetch/Expand、people Search/Resolve、minutes Search/Fetch。高频正式 binding 使用固定的官方 `oapi-sdk-go/v3`，请求逐次注入 user access token；`docs_ai` XML/citation Fetch 作为 SDK 未覆盖的窄 HTTP fallback。SDK 与 fallback 都受同一超时、响应大小和错误分类边界约束。

### executable Provider

One-shot JSON-RPC 2.0 over stdio。宿主验证 descriptor、方法、envelope、响应上限、ObjectRef、Projection 与分页一致性；进程崩溃不污染 Kernel 地址空间。

### record/replay

在 Provider 边界录制 descriptor、请求、结果或错误。回放 key 去掉临时 session ID，保留 identity scope。

## 12. Planner 与 Synthesis

Planner 负责策略：

```text
选择来源
query rewrite/source_queries
是否深读
生成 RetrievalPlan
```

Kernel 负责机制：

```text
能力检查
执行
并发/重试/预算
分页/去重/融合
Fetch/Expand/Session
```

Synthesis 将候选和 Artifact 转成带稳定 ID 与 source span 的 Evidence Pack。正文 chunk 按空行与 Markdown 标题切成不超过 600 字的段落，每个 chunk 保留与查询词重合最多的 4 段，`quote` 是段落原文，`source_span` 是它在 chunk 中的字符偏移；正文证据合计不超过 512 KiB。原生摘要与待办各成一条证据。`research` 到此为止并产生确定性 digest。

Research 的候选、Artifact、关系和证据取自本次计划输出、本次重排补读以及显式请求的关联补读。复用 Session 后，零命中保持为空；本次明确选中的缓存 Artifact 可正常返回，浅检索不自动读取历史缓存正文。

`fetch_related` 默认为 0。启用时，Research 从本轮已读对象中选择 `meeting.has_minute` 和 `message.links_to_document` 的目标，按目标 ID 去重，通过同一会话的 Fetch 补读妙记摘要或文档正文。这样既能复用已知关系，又能避免重复请求起点或递归遍历整个 Session。目标必须在调用者允许的来源内；有过滤条件时还必须属于本轮候选。表格、附件、群、联系人及已读对象不参与。显式 `max_fetches` 限制总数；未指定时，额外名额仅在主计划和重排完成后用于关联读取。返回的 `related_reads` 可把目标证据连接回原始命中。权限不足或预算耗尽按对象报错，保留其他证据。Planner 不能通过注入根 Fetch 或 Expand 打开此能力。

消息和邮件的自动补读以可引用的正文为主。可用时同时附上会话元数据，缺少群 ID 不影响正文成为证据。若要检查实际回复或相邻讨论，通过 `query` 显式选择会话、时间范围或话题。

Rules Planner 只清理明确的礼貌/操作前缀，保留业务词和时间限定词；改写结果通过 `source_queries` 传给 Provider，原始问题继续用于融合与证据。AI Planner 通过可选 `PlanWithPolicy` 接收 Research 的操作子集和调用者约束，在首次生成、一次修复及 Rules 回退时执行相同校验；原 `Planner.Plan` 接口保持可用。

AI 位于 Kernel 外，通过三个端口接入：

```text
PlannerModel → 生成受限 Plan，严格校验，最多修复一次，失败回退 rules
Reranker    → 只重排确定性 Top 30，失败保留原排序
Answerer    → 只读取 Evidence Pack，所有 claim 必须引用真实 evidence_id
```

AI 默认关闭；模型故障不会使 Search 或 Research 不可用。

Rules Planner 保留原始问题作为 Search 的 `query`，把压缩后的实际检索词放入每个已选来源的 `source_queries`；docs/mail 在此基础上按各自长度上限截断。

Research 重排及其补读沿用已完成 Plan 的截止时间和剩余检索预算。补读的调用数、读取数和字节计入返回的 `plan_result.budget`；预算不足或补读失败时保留已取得的证据，标记 `partial` 并返回 warnings。Planner 和 Answerer 仍使用各自配置的模型超时。
