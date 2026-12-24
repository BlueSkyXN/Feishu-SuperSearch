# lark-cli 兼容策略

## 1. 调用契约

- 使用 `exec.CommandContext` 参数数组；不使用 shell；
- 全局 `Identity.Profile` 传递为 `--profile`；
- 身份传递为 `--as user|bot`；
- 每次要求 `--format json`；
- stdout/stderr 分离并设大小上限；
- context 超时和取消终止子进程；
- 每个 lark-cli 子进程在隔离临时目录运行，命令结束后清理；
- 依据退出码与显式 CLI envelope 判定成功。

只在存在显式布尔字段 `ok` 时将输出识别为 CLI envelope：

```json
{"ok":true,"data":{}}
{"ok":false,"error":{}}
```

普通 OpenAPI JSON 即使也含 `data`，仍按 raw response 解析。不能用 `code == 0` 替代 CLI 进程成功语义。

## 2. 当前映射

| Provider | Search / Query | Fetch / Expand |
|---|---|---|
| `larkcli.docs` | `drive +search` | `docs +fetch` |
| `larkcli.messages` | `im +messages-search`、`im +chat-messages-list`、`im +threads-messages-list` | 单条 message get、指定 ID 批量 mget、关系提取 |
| `larkcli.chats` | `im +chat-search` | raw chat get |
| `larkcli.people` | `contact +search-user` | contact user get / Resolve |
| `larkcli.minutes` | `minutes +search` | `minutes +detail` |
| `larkcli.meetings` | `vc +search` | `vc +detail` / meeting→minute |
| `larkcli.calendar` | `calendar +search-event` | event get |
| `larkcli.tasks` | `task +search` | task get / structured Query |
| `larkcli.mail` | `mail +triage` | mailbox message get |
| `larkcli.base` | `base +record-search` | Query only |
| `larkcli.sheets` | `sheets +cells-search` | Query only |

Base/Sheets 不参加默认全局 Search。

消息的 `context` 只承载会话或话题归属。查看群内一段时间的历史或话题回复，用 `query --source messages`。命令探测确认支持 `--no-reactions` 后，消息搜索和历史查询跳过表情补全。搜索、会话历史和话题回复三个命令都支持时，能力快照记录 `supports_skipping_reactions=true`，下次启动可直接复用。`meetings` 和 `minutes` 都将 `person_ids` 传给 `--participant-ids`。

### 批量读取与局部读取

消息、会议和妙记每批最多 50 项。消息通过 `lark-cli api GET` 调用 `/open-apis/im/v1/messages/mget`，只请求指定的消息 ID，避免快捷命令额外展开话题。会议用 `vc +detail --meeting-ids`。妙记按相同的 Projection 分组，使用 `minutes +detail --minute-tokens`，涉及转写文件的请求仍逐项隔离。单条和批量结果都按对象自身的 ID 匹配，缺失、重复和失败对象各自返回错误。检索预算按 Provider 调用次数和对象数分别计算，一次 CLI 调用内部可能包含多个飞书请求。

解析消息中的文档链接时，只识别 `feishu.cn`、`larksuite.com` 及其子域的受支持路径。普通网页不会生成文档关系。表格、多维表格和附件分别标注为 `sheet`、`base`、`attachment`，不能直接按文档读取正文。

文档通过 `docs +fetch --doc-format xml --detail with-ids --scope ...` 读取目录或片段。返回值需要有 `fragment` 外层；缺失时按版本不兼容处理，不把意外的全文交给调用者。常规全文读取保留 Markdown 路径。

### Docs Search 的结构化对象边界

`drive +search` 可能在 `docs` 来源中返回 Docx 以外的 Sheet、Base 或普通 File。Adapter 会根据 `doc_types`/`file_type`/URL 将它们分别标记为 `sheet`、`base`、`attachment`，并把 `AvailableProjection` 置空。

这些候选**不能**直接传给 `larkcli.docs` 的 `docs +fetch`：该命令是 Docx Markdown Fetch，不是通用 Drive 文件读取。Provider 会在启动子进程前返回 `unsupported`，避免把 Sheet/Base/File token 错当成 Docx token。

- Base 内容应使用 `query --source base`，并提供 `app_token/table_id` container；
- Sheets 内容应使用 `query --source sheets`，并提供 spreadsheet token 和 `sheet_id`；
- 普通 File 当前只有搜索候选元数据，没有通过 `docs +fetch` 读取文件正文的路径。

### 妙记 transcript 输出边界

`minutes +detail --transcript` 会把转写保存为文件，而不是直接放入 stdout。Adapter 会显式传入一次性 `--output-dir`，在大小限制内读取唯一的 transcript 文本，然后删除临时目录；不会把 `minutes/` 写到仓库工作目录。仓库忽略规则、Docker context 和源码打包也都排除意外残留的 `minutes/`。

没有转写文件或文件为空时，组合请求可以返回已取得的摘要、待办或章节，同时报告缺少 `content`。多个文件、读文件失败和超过大小上限仍按错误处理。待办的 `content` 用作引文，`assignees` 显示在证据文字中。章节的 `title` 和 `summary_content` 对应 `chapter_N`，待办对应 `todo_N`，两者的编号从各自源数组的第 1 项开始。

## 3. 版本漂移

Parser 策略：

- 忽略未知字段；
- 在有限深度内寻找候选数组；
- 为 ID/title/snippet/time 配置字段别名；
- `Provenance.RawRef` 仅在进程内用于诊断，不参与 JSON 序列化；
- 缺失 canonical ID 时由 Kernel 根据 scope/kind/native ID 生成；
- 对新版 envelope 与 raw JSON 分支分别测试。

`doctor` 探测成功后，Provider Descriptor 会记录实际 `lark-cli --version` 输出；singleflight key 也包含 Provider version，防止升级后复用旧 in-flight 结果。

## 4. Scope 与身份

命令存在不代表当前身份能调用。`doctor` 会验证：

- 可执行文件；
- `lark-cli --version`；
- 每个 Provider operation 对应的命令是否存在；
- 各 operation 依赖的关键 flags 是否仍出现在命令帮助中。

这属于无租户数据的 capability handshake。`unsupported` 或 `version_incompatible` 只会让对应 operation 在执行前选择兼容备用实现；不会连带禁用同 Provider 的其他 operation。该检查不会代替 OAuth、scope 或对象可见性验证。

具体查询仍可能因以下原因失败：

```text
OAuth profile 不存在
user/bot 身份不符合接口
应用 scope 未开通
用户可见范围不足
对象本身无访问权限
CLI 版本的参数或输出发生变化
```

引擎将这类失败映射到每来源状态，其他来源继续执行。

## 5. 已知边界

- Drive Search v2 query 上限短，Planner 应使用 `source_queries.docs`；
- Calendar Fetch 需要 `calendar_id/event_id`；
- Mail Fetch 最好保留 `mailbox_id/message_id`；
- Base container 的 native ID 约定为 `app_token/table_id`；
- Sheets Query 需要 spreadsheet token，sheet ID 作为 filter；
- shortcut 可能已做详情增强，`ReturnedProjection` 用于避免重复 Fetch；
- 某些 shortcut 不支持真正批量 Fetch，Kernel 会按 `MaxFetchItems=1` 切批。

## 6. 历史真实验收边界

下表为早期只读验收记录。后续版本的只读验证范围见 [README 的真实飞书后端说明](../README.md#41-lark-cli-模式)。更换 CLI、账号或租户后需要重新确认。

| 状态 | 来源 |
|---|---|
| 成功 | docs、messages、chats、people、minutes、meetings、tasks |
| `missing_scope` | calendar、mail |
| 缺测试对象，未完成 | Base、Sheets |

脱敏 fixture 覆盖解析、参数和错误映射。实际验收还要检查目标身份、授权范围和可见对象，Base、Sheets 需要已知的表或工作表。

## 7. Live fixture 建议

目标环境执行：

```bash
sfs --backend larkcli --profile work --as user doctor
sfs --backend larkcli --profile work --as user \
  --record-dir .tmp/live-fixture \
  search "最小可见关键词" --sources docs,messages,minutes
```

录制目录可在 CI 中用 `--replay-dir` 离线回归。Fixture 应脱敏后进入仓库。
