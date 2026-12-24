---
name: super-feishu-search
description: 使用 SuperFeishuSearch 在飞书文档、消息、群、联系人、妙记、会议、日程、任务和邮件中检索，并按需读取证据。
---

# SuperFeishuSearch

## 何时使用

跨来源找资料时先调用 `feishu_search`。已经知道容器且需要查询记录、消息历史或任务状态时，直接调用 `feishu_query`。涉及决策和进展的问题，先定位少量原始材料，再核对后续变化。

## 标准流程

1. 调用 `feishu_search`，通常每来源 5–10 条，总候选不超过 40–60 条。搜索、翻页、Query、Fetch、Research、Ask 和会话查询优先用 `view=compact`。
2. 查看每个候选的 `ref.source`、`ref.kind`、`snippet`、`projection` 和 `available_projection`。检查来源的 `filters.ignored`，未应用的条件需另行核实。保留 `session_id`，后续读取可只传 `ref.canonical_id`。
3. 只选最相关且来源多样的 3–8 个对象。
4. 调用 `feishu_fetch`：
   - 文档：长文档优先使用 `projection:["structure"]` 搭配 `document:{"scope":"outline"}`，或 `projection:["content"]` 搭配 `document:{"scope":"keyword","keyword":"检索词","context_after":1}`。需要整节时用 `document:{"scope":"section","start_block_id":"标题块 ID"}`，需要全文时省略 `document`。
   - 消息：优先读取 `content,relations`。`context` 只表示所属会话等元数据，不能据此声称看过前后消息。
   - 妙记：先读 `summary`，需要章节时加 `structure`，需要逐字稿再读 `content`。若同一项同时含 `artifact` 和 `error`，按实际投影使用已取得的证据并说明缺项。
   - 任务：`content`
   - 会议：`content,relations`
5. 基于 Artifact 内容回答，并引用 `ref.url` 或 `source_ref`。需要原始卡片或富文本字段时用 `feishu_fetch` 的 `view=full`。

## 结构化查询

以下场景优先 `feishu_query`，不要强行全文搜索：

- 未完成任务
- 已知 Base/Table 后查记录
- 已知 Sheet 后查单元格
- 查看消息前后讨论时用 `source=messages` 和 `container:{"kind":"chat","native_id":"oc_example"}`，用 `filter.after`、`filter.before` 给出带时区的时间窗口。话题回复用 `container:{"kind":"message","native_id":"om_example"}` 或 `container:{"kind":"thread","native_id":"omt_example"}`。翻页把 `continuation.cursor` 放回同一 Query 的 `cursor`。

## 关系展开

仅在存在明确关系需求时调用 `feishu_expand`：

- meeting → minute
- message → document

默认深度 1，最大深度 2。

## 追查决策和进展

例如用户问“上次评审决定了什么，哪些整改还没完成”，先从会议和妙记确定评审日期、决议及责任人。只有会议记录时，沿 `meeting.has_minute` 找到对应妙记。用原文中的事项名分别查任务，按需传 `completed:false` 和 `assignee`。若后续消息只写“按第二个方案执行”，再读取对应话题或附近一段时间的讨论，核对方案所指。分别引用原决议和后续进展，区分“任务未完成”和“没有查到任务状态”。证据已经足够时停止补搜。

## 继续分页

第一轮结果不足，并且 response 中某来源 `has_more=true` 时，调用 `feishu_continue`。不要把所有来源翻到底。

## 有界深度检索

`feishu_research` 默认搜索并补读证据。只想筛选候选时传 `deep=false`。`view=compact` 保留证据、摘要、来源状态和告警，`view=full` 额外返回候选包和已读对象包，排查执行过程才用 `view=debug`。回答以 Evidence Pack 为依据。

决议可能只写在妙记、消息可能只给文档链接时，可给 `feishu_research` 或 `feishu_ask` 传 `fetch_related:1` 或 `2`。同时允许 `meetings,minutes` 或 `messages,docs`。该项默认关闭，最多 5 个目标，只追一跳。指定过滤条件后，未进入当前候选的目标会跳过。用 `related_reads[].to_id` 对照证据的 `source_ref.canonical_id`，不要仅凭关系或会议标题推断结论。

## 基于证据问答

当 `feishu_ask` 可用且用户需要综合结论时，可以直接调用它。它会执行检索、深读、证据提取，再让 Answerer 只依据 Evidence Pack 回答。

- 每个 claim 的 `evidence_ids` 必须存在于返回的 Evidence Pack；
- 引用展示 `citation.quote` 与 `citation.url`，不要只显示模型文本；
- `partial=true` 或 warnings 非空时，向用户说明覆盖边界；
- 返回 `unsupported` 表示本机未启用 AI，改用 `feishu_research`，不要自行编造答案。

## 错误处理

- 某个来源 `missing_scope`：保留其他来源结果，并说明该来源不可用。
- `partial=true`：不要声称检索覆盖完整。
- 没有证据：明确说未找到，不根据标题或 snippet 编造结论。
- 不要直接生成或拼接任意 `lark-cli` shell 命令；使用结构化工具。
