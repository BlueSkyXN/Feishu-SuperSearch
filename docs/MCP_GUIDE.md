# MCP 指南

## 1. 启动方式

```bash
sfs --backend mock mcp
```

真实飞书：

```bash
sfs --backend larkcli --profile work --as user mcp
```

`--profile`、`--as` 是工具调用的默认身份：调用参数省略 `identity` 或其中的 `profile`、`mode` 时，使用启动时的值。启动时显式给出的值同时限定了范围，调用参数要求其他 profile 或 mode 时返回 `identity_required`（`subtype=identity_pinned`）；启动时未给出的字段由调用参数选择。

MCP 使用 stdio：

- stdin：MCP 请求；
- stdout：只输出协议消息；
- stderr：宿主可收集的诊断信息。

工具结果同时提供 `structuredContent` 和 `content[0].text`，后者是同一对象的单行 JSON。客户端按需读取其中一种即可。

不要通过会向 stdout 打日志的 shell 包装器启动 MCP。

`tools/call` 并发执行，最多同时 4 个，响应按 `id` 对应，顺序不保证与请求一致；其他请求按收到的顺序立即应答。发送 `notifications/cancelled`（`params.requestId`）可取消进行中的调用，被取消的调用不再返回响应。

## 2. 工具列表

| 工具 | 作用 |
|---|---|
| `feishu_search` | 多来源搜索，返回 Candidate、来源状态、Cursor 和 Session |
| `feishu_continue` | 继续已有 Session 的来源分页 |
| `feishu_query` | 查询任务、Base、Sheets，或读取指定会话和话题的消息 |
| `feishu_fetch` | 读取正文、上下文、原生摘要、结构、关系或附件 |
| `feishu_expand` | 沿受支持关系发现关联对象，最大深度 2 |
| `feishu_resolve` | 内置后端按姓名等关键词查找人员，返回匹配的 ObjectRef |
| `feishu_research` | 有界 Search→Fetch→Evidence 流程 |
| `feishu_ask` | 基于 Evidence Pack 的可选 AI 问答；返回 claims/citations |
| `feishu_get_session` | 读取完整 Session |
| `feishu_capabilities` | 查看 Provider、身份和 Projection 能力 |

所有工具都声明为只读语义；具体飞书 OpenAPI 的 risk 标记仍由上游身份和接口决定。

当前共 10 个工具。`feishu_research` 保持确定性语义；`feishu_ask` 不会在 AI 未启用时伪装成功，而会返回 `isError=true` 和 `unsupported` 结构化错误。

每个工具都声明了输入和输出 Schema。实际来源取决于当前后端和启用的操作。`feishu_capabilities` 可以查看来源、批量限制、支持的 Projection 和局部文档读取能力。`probe=true` 检查版本和命令兼容性，当前账号能否访问指定对象仍需以实际结果为准。

### 选择返回内容

`feishu_search`、`feishu_continue`、`feishu_query`、`feishu_fetch`、`feishu_get_session`、`feishu_research` 和 `feishu_ask` 支持 `view`。省略该参数保留已有响应结构。

| 参数 | 适用场景 | 返回内容 |
|---|---|---|
| `compact` | 日常检索 | 搜索和查询返回精简候选。Fetch 保留正文、来源和逐项错误，省略重复的原始字段。会话返回已读对象索引，省略正文和事件。Research 返回证据、摘要、会话 ID、来源状态和告警，无证据时附精简候选。Ask 同时保留回答和引用 |
| `full` | 复核原文 | Research 和 Ask 返回候选包、已读对象包和证据包，省略计划和事件。其他工具沿用完整响应 |
| `debug` | 诊断 | 原始完整响应，Research 和 Ask 含执行计划、预算和事件 |

`view` 只改变输出。要减少读取次数，给 `feishu_research` 传 `"deep":false` 可只找候选，或者用 `fetch_top_k` 限制补读数量。省略 `deep` 时默认深读。`feishu_ask` 始终深读。

精简视图的 `budget` 显示实际用量，Ask 中位于 `research.budget`。`calls_used` 统计 Provider 调用次数，`fetches_used` 统计实际向 Provider 请求读取的对象数。命中缓存无需再次调用。一次批量调用可读取多个对象。

Research 的 `compact` 和 `full` 视图在 `errors[节点 ID].details.items` 中列出读取失败或内容缺失的对象。即使只有一项失败，也可以用该项的 `ref` 和 `error` 定位原因并选择重试对象。Ask 对应字段在 `research.errors` 下。

`feishu_fetch` 的精简视图保留 `chunks`、`summary`、消息的 `metadata.context`、文档的引用表和逐项错误。已有正文或摘要时，会从飞书文档、消息和妙记的原始元数据中省略对应内容字段。需要原始卡片、富文本 JSON 或完整元数据时用 `view=full`。同一项可能同时返回 `artifact` 和 `error`，例如妙记有摘要但没有逐字稿，可先用已有证据并说明缺项。

```json
{"query":"项目评审","sources":["meetings","minutes"],"filters":{"person_ids":["ou_example"]},"deep":false,"view":"compact"}
```

检查每个来源的 `filters.applied` 和 `filters.ignored`。被忽略的条件没有参与该来源的检索。未提供报告的来源需要单独核实。例如会议中的 `person_ids` 指参会人，查消息发送人要用 `sender_ids`。

## 3. 推荐 Agent 调用顺序

### 找对象

```text
feishu_search
→ 展示候选或直接返回链接
```

### 回答事实问题

```text
feishu_search
→ 从 Candidate 中选择少量高相关对象
→ feishu_fetch
→ 仅依据 Artifact/Evidence 回答
```

### 多跳对象

已知需要核对会议决议或消息中的文档时，`feishu_research` 和 `feishu_ask` 可用 `fetch_related` 自动补读一跳。默认 0，开启时可选 1–5。补读本轮已选会议关联的妙记时，只用摘要和待办生成证据。补读已选消息关联的文档时，使用文档正文。显式来源和总预算仍有效；有筛选条件时仅补读本轮候选中的目标。

补读关联妙记时，`lark-cli` 请求摘要和待办。如果由 OpenAPI 读取妙记（例如在 `hybrid` 模式下），接口还可能返回章节和逐字稿。即使这些内容没有用于生成证据，本地保存的检索会话中仍可能包含它们。默认存储为 SQLite。

```json
{"query":"评审会","sources":["meetings","minutes"],"fetch_top_k":1,"fetch_related":1,"view":"compact"}
```

精简视图在 Research 结果的 `related_reads` 中记录每次尝试，完整视图放在 `artifact_pack.related_reads`。用 `to_id` 匹配证据的 `source_ref.canonical_id`，用 `from_id` 找回起点。若有 `error`，引用已经成功读取的内容并说明缺口。需要自选关系、局部读取或进一步查证时，可以手动展开：

```text
feishu_search / feishu_resolve
→ feishu_expand
→ feishu_fetch
→ 回答
```

### 第一轮不足

```text
检查 source status 与 continuation
→ feishu_continue 或更精确的 feishu_search
→ 再选择 Fetch
```

不要一开始对所有 Candidate 执行全文 Fetch。

## 4. Candidate 选择

Agent 应优先考虑：

1. `fused_score`；
2. 标题和 snippet 是否直接命中；
3. 时间与人员过滤；
4. 来源是否适合问题；
5. 当前 `projection` 是否已足够；
6. `available_projection` 是否能补齐所需内容；
7. 多来源发现与 provenance。

推荐每轮 Fetch 5–10 个对象，而不是几十个对象全文读取。

## 5. Session

`feishu_search` 返回的 `session_id` 应传给后续：

- `feishu_continue`；
- `feishu_fetch`；
- `feishu_expand`；
- `feishu_get_session`。
- 对需要最终回答且 AI 已启用的请求，可直接使用 `feishu_ask`；其 citation ID 必须能回溯到返回的 Evidence Pack。

Session 可以避免重复 Fetch，并保留 Cursor、Artifact 和来源状态。Session 与 identity scope 绑定，不能跨用户/profile 复用。

## 6. Projection

| Projection | 用途 |
|---|---|
| `head` | ID、标题、类型、作者、时间等元数据 |
| `snippet` | 搜索命中摘要 |
| `summary` | Provider 原生摘要，如妙记摘要 |
| `structure` | 文档目录、妙记章节、线程结构 |
| `content` | 正文或相关内容块 |
| `context` | 会话、话题、父消息或邮箱等归属元数据 |
| `relations` | 关联对象 |
| `attachments` | 附件信息 |

Agent 应只请求解决当前问题所需的 Projection。

### 查阅真实消息历史

通过 `feishu_query` 指定 `source=messages`。`chat` 使用 `oc_` ID，支持 RFC3339 格式的 `after` 和 `before`。话题回复使用 `message` 与 `om_` ID，或 `thread` 与 `omt_` ID。`order` 可选 `asc` 或 `desc`。每页最多 50 条。下一页在相同 Query 中传入返回的 `continuation.cursor`。

```json
{"source":"messages","container":{"kind":"chat","native_id":"oc_example"},"filter":{"after":"2026-07-20T10:00:00+08:00","before":"2026-07-20T10:10:00+08:00","order":"asc"},"limit":10,"view":"compact"}
```

### 只读文档的相关部分

在同一会话中，`feishu_fetch` 可以只传 `ref.canonical_id`。先看目录或关键词，再用返回的块 ID 查看指定章节。局部读取返回带范围标记的 XML 片段。即使已缓存全文，也只返回指定范围。

```json
{
  "session_id":"rs_example",
  "items":[
    {"ref":{"canonical_id":"feishu:scope:document:doc_example"},"projection":["structure"],"document":{"scope":"outline","max_depth":3}},
    {"ref":{"canonical_id":"feishu:scope:document:doc_example"},"projection":["content"],"document":{"scope":"keyword","keyword":"延期|上线","context_after":1}}
  ]
}
```

`section` 需要 `start_block_id`，`range` 至少需要起点或终点之一。省略 `document` 时使用常规读取和缓存。

## 7. 宿主配置示例

不同 MCP Host 的配置格式不同，核心命令形式如下：

```json
{
  "command": "/absolute/path/to/sfs",
  "args": [
    "--backend", "larkcli",
    "--profile", "work",
    "--as", "user",
    "mcp"
  ]
}
```

工作目录应能访问配置文件和外部 Provider/Planner 脚本。需要固定配置时：

```json
{
  "command": "/absolute/path/to/sfs",
  "args": ["--config", "/absolute/path/to/config.json", "mcp"]
}
```

## 8. 错误处理

Agent 不应把下面情况都解释为“没有搜索结果”：

- `missing_scope`；
- `identity_required`；
- `deadline_exceeded`；
- `rate_limited`；
- Provider `parse_error`；
- `partial=true`；
- 某来源 `status=failed`。

应向用户明确说明可用来源与失败来源，并在必要时缩小范围或请求正确身份。

## 9. 与 SKILL 的关系

`skills/super-feishu-search/SKILL.md` 只描述调用策略；MCP 提供结构化工具；Retrieval Kernel 负责实际执行。不要在 SKILL 中复制 lark-cli 的具体多步命令链。
