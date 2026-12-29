# HTTP API

完整机器可读契约：[`api/openapi.yaml`](../api/openapi.yaml)。

## 1. 启动

```bash
sfs --backend mock serve --listen 127.0.0.1:3765
```

默认最大请求体为 4 MiB。服务端不会自动添加用户认证，因此只允许监听回环地址。请求 `Host` 必须是 `localhost` 或回环 IP；带 `Origin` 的浏览器请求必须与当前 Host 严格同源，`127.0.0.1:5173` 不能跨端口调用 `127.0.0.1:3765`。远程访问应由同机、受信任且带认证的反向代理转发到回环监听地址。

## 2. 端点

| 方法 | 路径 | 作用 |
|---|---|---|
| `GET` | `/v1/health` | 服务状态 |
| `GET` | `/v1/capabilities?probe=true` | Provider 能力与可选 Health 探测 |
| `POST` | `/v1/search` | 联邦搜索 |
| `POST` | `/v1/search/continue` | 继续 Session 分页 |
| `POST` | `/v1/query` | 结构化/对象内查询 |
| `POST` | `/v1/fetch` | 物化指定 Projection |
| `POST` | `/v1/expand` | 展开关系 |
| `POST` | `/v1/resolve` | 内置后端按姓名查找人员引用 |
| `POST` | `/v1/plans:execute` | 执行 RetrievalPlan；支持 SSE |
| `POST` | `/v1/research` | Search→Fetch→Evidence；支持 SSE |
| `POST` | `/v1/ask` | Research→Evidence-grounded Answer；AI 可选；支持 SSE |
| `GET` | `/v1/sessions` | Session 列表 |
| `GET` | `/v1/sessions/{id}` | Session 详情 |
| `DELETE` | `/v1/sessions/{id}` | 删除 Session |

## 3. Search

```bash
curl -sS http://127.0.0.1:3765/v1/search \
  -H 'Content-Type: application/json' \
  -d '{
    "query":"A 项目 延期",
    "source_queries":{
      "docs":"A 项目 延期",
      "messages":"A 项目 延期 决定"
    },
    "sources":["docs","messages","minutes"],
    "filters":{
      "after":"2026-07-01T00:00:00+08:00",
      "doc_types":["docx","wiki"]
    },
    "identity":{
      "profile":"work",
      "mode":"user"
    },
    "limit":40,
    "limit_per_source":8,
    "budget":{
      "deadline_ms":8000,
      "max_calls":24,
      "max_pages_per_source":2
    },
    "strategy":{
      "profile":"balanced",
      "fusion":"weighted_rrf",
      "pagination":"adaptive"
    }
  }'
```

响应核心字段：

```json
{
  "session_id":"rs_...",
  "query":"A 项目 延期",
  "candidates":[],
  "sources":[],
  "continuations":[],
  "partial":false,
  "budget":{},
  "stats":{}
}
```

`partial=true` 表示至少一个来源失败、超时或预算不足，但已有结果仍然有效。

`sources[].filters.applied` 和 `sources[].filters.ignored` 分别表示该来源使用和忽略的条件名。例如传入 `person_ids` 时，会议和妙记按参会人查，日程按参与人查，任务按负责人查。群消息请传 `sender_ids`。即使来源查询成功，也需检查 `ignored`。未报告时不应推断所有条件已生效。

## 4. Continue

```bash
curl -sS http://127.0.0.1:3765/v1/search/continue \
  -H 'Content-Type: application/json' \
  -d '{
    "session_id":"rs_...",
    "sources":["messages"],
    "max_additional_pages":1,
    "identity":{"profile":"work","mode":"user"}
  }'
```

Session ID 不能跨 identity scope 继续；`scope_key` 是服务端派生字段，客户端传入值不会被信任。

`Continue` 返回的是最近一次 Search 及其续页的候选，不会混入同一 Session 中更早搜索的对象；早先的对象仍保留在 Session 里，可用 Fetch/Expand 读取。后续分页因预算或上游错误失败时，响应保持 `partial` 并保留有效游标，下一次 Continue 从失败页重试。

请求省略 `identity` 或其中的 `profile`、`mode` 时，使用 `sfs serve` 启动时 `--profile`、`--as` 的值。启动时显式给出的值不能被请求改成其他值，否则返回 403 `identity_required`（`subtype=identity_pinned`）；启动时未给出的字段可按请求选择。

## 5. Query

```bash
curl -sS http://127.0.0.1:3765/v1/query \
  -H 'Content-Type: application/json' \
  -d '{
    "source":"tasks",
    "filter":{"query":"A 项目","completed":false},
    "identity":{"profile":"work","mode":"user"},
    "limit":50
  }'
```

对象内 Base Query：

```json
{
  "source":"base",
  "container":{
    "source":"base",
    "kind":"base_table",
    "native_id":"app_token/table_id"
  },
  "filter":{
    "keyword":"延期",
    "search_field":"项目名称"
  },
  "identity":{"profile":"work","mode":"user"}
}
```

消息历史通过 `lark-cli` 查询。指定 `chat` 和群 ID 可用带时区的 `after`、`before` 限定时间，指定 `message` 和消息 ID（`om_`）或 `thread` 和话题 ID（`omt_`）则读取话题回复。每次最多 50 条。继续时把返回的 `continuation.cursor` 填入原查询的 `cursor`。

```json
{
  "source":"messages",
  "container":{"kind":"chat","native_id":"oc_example"},
  "filter":{"after":"2026-07-20T10:00:00+08:00","before":"2026-07-20T10:10:00+08:00","order":"asc"},
  "limit":10
}
```

## 6. Fetch

```bash
curl -sS http://127.0.0.1:3765/v1/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "session_id":"rs_...",
    "identity":{"profile":"work","mode":"user"},
    "items":[
      {
        "ref":{"canonical_id":"feishu:scope:minute:min_xxx"},
        "projection":["summary","structure","relations"]
      }
    ]
  }'
```

Artifact 只声明实际已经物化的 Projection。单项失败可能与成功项同时存在。

同一次请求读取妙记的摘要、章节和逐字稿时，如果只有部分内容可用，同一个 `items[]` 可以同时有 `artifact` 和 `error`。此时 `partial=true`，`error.subtype` 为 `partial_projection`，缺项见 `error.details.missing_projection`。例如已有摘要但缺少逐字稿时，可用摘要和待办作证据；只有 `projection` 含 `content` 才表示已获得逐字稿。若只请求逐字稿且缺失，该项只返回错误。

消息的 `context` 是所属群、话题或父消息等元数据。看实际聊天记录请调用上面的 Query。

文档可通过每项的 `document` 对象限定范围。`outline` 只用 `structure`，`keyword`、`section`、`range` 用 `content` 并可附加 `structure`。`section` 需要 `start_block_id`，`range` 至少需要 `start_block_id`、`end_block_id` 之一。范围不同的请求分别读取，片段在 `artifact.chunks` 中返回，`artifact.document` 保留选择条件。全文和片段互不替代。

```json
{
  "session_id":"rs_example",
  "items":[{
    "ref":{"canonical_id":"feishu:scope:document:doc_example"},
    "projection":["content"],
    "document":{"scope":"keyword","keyword":"上线|延期","context_before":1,"context_after":1}
  }]
}
```

带 `session_id` 时，每个 ObjectRef 必须已经由该 Session 的 Candidate、Artifact 或 Relation 发现；服务端不会把客户端提供的任意 ID 当作已授权的 Session 对象。

## 7. Expand

```bash
curl -sS http://127.0.0.1:3765/v1/expand \
  -H 'Content-Type: application/json' \
  -d '{
    "session_id":"rs_...",
    "identity":{"profile":"work","mode":"user"},
    "ref":{"canonical_id":"feishu:scope:meeting:m_xxx"},
    "relations":["meeting.has_minute"],
    "max_depth":2
  }'
```

与 Fetch 相同，带 `session_id` 的 Expand 只能从该 Session 已发现的 ObjectRef 开始。

## 8. Resolve

```bash
curl -sS http://127.0.0.1:3765/v1/resolve \
  -H 'Content-Type: application/json' \
  -d '{
    "source":"people",
    "text":"张三",
    "identity":{"profile":"work","mode":"user"},
    "limit":10
  }'
```

## 9. RetrievalPlan JSON

```bash
curl -sS http://127.0.0.1:3765/v1/plans:execute \
  -H 'Content-Type: application/json' \
  --data-binary @examples/plan-search-fetch.json
```

非流式响应：

```json
{
  "result":{},
  "events":[]
}
```

## 10. RetrievalPlan SSE

```bash
curl -N http://127.0.0.1:3765/v1/plans:execute \
  -H 'Content-Type: application/json' \
  -H 'Accept: text/event-stream' \
  --data-binary @examples/plan-search-fetch.json
```

事件类型：

```text
event: retrieval
data: {...}

event: result
data: {...}
```

客户端断开连接后，请求 Context 会取消，正在执行的 Provider 应响应取消。

## 11. Research

```bash
curl -sS http://127.0.0.1:3765/v1/research \
  -H 'Content-Type: application/json' \
  -d '{
    "query":"A 项目为什么延期，还有哪些任务未完成",
    "sources":["docs","messages","minutes","tasks"],
    "identity":{"profile":"work","mode":"user"},
    "limit":40,
    "deep":true,
    "fetch_top_k":6
  }'
```

返回 PlanResult、Candidate Pack、Artifact Pack、Evidence Pack 和确定性 Summary。Evidence 包含稳定 `id`、`claim_type`、`source_ref`、`projection`、`source_span`、原文引用、时间和 URL。

`deep` 默认为 `true`。显式传 `false` 时只检索候选，不执行 `map_fetch`，也不从历史正文提取证据。JSON 与 SSE 遵循同一规则。Go 客户端用 `ResearchShallow` 显式请求浅检索，`Research` 的零值请求保留默认深读行为。`/v1/ask` 始终深读。

`/v1/research` 和 `/v1/ask` 都接受 `fetch_related`，默认 0。深读时传 1–5，可沿本轮已经读取的会议或消息补读对应的妙记摘要或文档正文。只走一跳，不读取聊天历史。`sources` 必须允许目标来源；指定了过滤条件时，目标还须出现在本轮候选中。

```json
{"query":"评审会","sources":["meetings","minutes"],"fetch_top_k":1,"fetch_related":1}
```

每次尝试都记录在 `artifact_pack.related_reads`。`from_id` 和 `to_id` 是对象的 `canonical_id`，可以用 `to_id` 匹配 `evidence_pack.evidence[].source_ref.canonical_id`。缓存命中有 `cached=true`。权限、超时和预算不足等错误保留在对应的 `error` 中，同时返回 `partial` 和告警，已读证据仍可使用。Ask 的这些字段位于 `research` 下。SSE 有实际补读时会在 `evidence` 前发送 `related` 进度事件。

补读妙记仅将摘要和待办交给问答，即使同一会话已缓存完整逐字稿。`native_summary` 的 `quote` 保留详情中的原生摘要。消息补读只跟随当前消息自身的文档链接，文档仅提供正文。

主计划的读取节点按请求顺序将逐项错误保留在 `plan_result.nodes[节点 ID].error.details.items`，每项包含 `ref` 和 `error`。只有一个对象出错时也可以从该列表取得对象 ID，节点仍保留原错误类型和缺失字段等详情。

`budget.max_fetches` 明确给出时是整个流程的上限。省略时，主计划和重排的读取数上限为 `fetch_top_k`，关联补读阶段再增加 `fetch_related` 个名额。所有阶段共用检索截止时间、调用数和字节预算。`plan_result.budget` 包括关联补读的实际消耗。

Web 使用 POST `fetch` 和 `ReadableStream` 消费 SSE，不使用无法携带请求体的 `EventSource`：

```bash
curl -N http://127.0.0.1:3765/v1/research \
  -H 'Content-Type: application/json' \
  -H 'Accept: text/event-stream' \
  -d '{"query":"A 项目为什么延期","sources":["docs","messages"]}'
```

## 12. Ask

```bash
curl -sS http://127.0.0.1:3765/v1/ask \
  -H 'Content-Type: application/json' \
  -d '{
    "query":"A 项目为什么延期",
    "sources":["docs","messages","minutes"],
    "identity":{"profile":"work","mode":"user"},
    "fetch_top_k":8
  }'
```

`answer.claims[].evidence_ids` 必须全部存在于 `research.evidence_pack.evidence[].id`；`citations` 回填对应 ObjectRef、quote 和 URL。AI 未启用时返回 `501 unsupported`。模型运行中失败时返回确定性证据摘要、`partial=true` 和 warning，Search/Research 不受影响。

该校验防止引用不存在的 ID，但不做 Claim 与 quote 的自动语义蕴含证明；调用方应把 Citation 当作可复核来源，而不是自动事实核验结论。

Research 与 Ask 的 SSE 事件契约：

```text
event: progress
data: {"type":"progress","phase":"planning","message":"...","time":"..."}

event: retrieval
data: {"type":"retrieval","phase":"retrieving","retrieval":{...},"time":"..."}

event: result
data: <ResearchResult 或 AskResult>
```

运行时硬错误使用唯一终态 `event: error`，payload 与 JSON Error Envelope 相同。成功流必须以唯一 `result` 收口；`result` 后不得再出现业务事件。客户端遇到没有 `result`/`error` 的 EOF 应视为 `stream_incomplete`，且不得自动重试 POST，以免重复检索、Fetch 或模型调用。

真实阶段为 `capabilities`、`planning`、`retrieving`、可选 `reranking`、`evidence`、`research_complete`；Ask 随后增加 `answering` 和 `complete`。这些事件不伪造百分比。

Research/Ask 的不可信 AI 或外部 Planner 计划会再次被服务端约束：固定调用者 query、filters、sources、limit、identity、fetch 数量和 Projection，并只允许 Search、MapFetch 与纯变换节点。结构化 Query、Resolve、Expand 和显式对象操作应调用对应端点。

## 13. Session

Session API 使用 query 参数选择 identity scope：

```bash
curl -sS 'http://127.0.0.1:3765/v1/sessions?profile=work&mode=user'
curl -sS 'http://127.0.0.1:3765/v1/sessions/rs_xxx?profile=work&mode=user'
curl -X DELETE 'http://127.0.0.1:3765/v1/sessions/rs_xxx?profile=work&mode=user'
```

`mode` 只能是 `auto`、`user` 或 `bot`；省略的参数同样取启动时的 `--profile`、`--as`。列表只返回当前 scope 的 Session；读取、删除或 Continue 其他 scope 的 Session 会失败。

两个 GET 接口都可传 `view=compact`，适合加载历史列表和恢复搜索。省略或传 `view=full` 仍返回原来的会话快照。

| 请求 | 精简视图返回 |
|---|---|
| `GET /v1/sessions?view=compact` | `sessions[]` 中每项有 `id`、创建和过期时间、`query`、最近搜索的候选数 `candidate_count`、整个会话的已读对象数 `artifact_count` |
| `GET /v1/sessions/{id}?view=compact` | 在上述字段之外返回最近一次搜索的 `candidates`、`source_runs` 和 `frontiers`，可用 `/v1/search/continue` 继续翻页 |

两种精简视图都省略正文、已读对象列表、关系和执行事件。旧快照如果没有记录最近搜索的候选范围，恢复时沿用全部候选；有记录且最近一次搜索没有命中时，候选列表为空。Go 客户端可用 `SessionSummaries(ctx, identity)` 和 `SessionOverview(ctx, id, identity)`。传入空身份会继承服务端默认值。

## 14. 错误与 HTTP 状态

错误 Envelope：

```json
{
  "ok":false,
  "error":{
    "type":"missing_scope",
    "message":"...",
    "retryable":false
  }
}
```

| Error type | HTTP |
|---|---:|
| `invalid_request` | 400 |
| `not_found` | 404 |
| `missing_scope` / `identity_required` | 403 |
| `rate_limited` | 429 |
| `unsupported` | 501 |
| `deadline_exceeded` | 504 |
| `budget_exhausted` | 422 |
| `cancelled` | 499 |
| 其他 | 500 |

来源级错误通常放在成功的 SearchSnapshot 内，不一定转换为整个请求失败。

## 15. 客户端注意事项

- 为每个请求设置客户端超时；
- 处理 `partial=true`；
- 保留 `session_id`，避免重复搜索和 Fetch；
- 不要把不同用户的 Session ID 混用；
- 对 SSE 做断线和唯一 `result`/`error` 终态检查；
- 反向代理不要缓冲 SSE；
- 公网部署前必须增加认证与 TLS。

所有 JSON 请求严格拒绝未知字段和多余 JSON 值。`/v1/plans:execute` 会在启动任何 Provider 之前执行 `retrieval-plan/v1` Schema 与语义校验。
