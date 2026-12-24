package mcp

import (
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/research"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

type schema = map[string]any

func enum(values ...string) schema { return schema{"type": "string", "enum": values} }
func array(item schema) schema     { return schema{"type": "array", "items": item} }
func bounded(minimum, maximum int) schema {
	return schema{"type": "integer", "minimum": minimum, "maximum": maximum}
}

// 由已注册的操作决定哪些来源适用于当前工具。权限仍以每次请求的实际结果为准。
func (s *Server) sourceSchema(op kernel.Operation) schema {
	var sources []string
	if s.App != nil && s.App.Registry != nil {
		for _, source := range s.App.Registry.Sources() {
			if p, ok := s.App.Registry.ForOperation(source, op); ok {
				if op == kernel.OpQuery && p.Descriptor().Backend == "mock" && source != kernel.SourceTasks {
					continue
				}
				sources = append(sources, string(source))
			}
		}
	}
	if len(sources) == 0 {
		return schema{"type": "string", "description": "当前未发现可用来源，请先调用 feishu_capabilities。"}
	}
	return enum(sources...)
}

func resultSchema(properties schema, required ...string) schema {
	// JSON 中没有命中的切片可能为 null。错误响应与成功响应共用 structuredContent。
	properties["ok"] = schema{"type": "boolean"}
	properties["error"] = schema{"type": "object", "required": []string{"type", "message"}}
	return schema{"type": "object", "properties": properties, "anyOf": []schema{
		{"required": required},
		{"required": []string{"ok", "error"}, "properties": schema{"ok": schema{"const": false}}},
	}}
}

func (s *Server) tools() []tool {
	str := schema{"type": "string"}
	text := schema{"type": "string", "minLength": 1}
	boolean := schema{"type": "boolean"}
	object := schema{"type": "object"}
	positive := schema{"type": "integer", "minimum": 1}
	nonNegative := schema{"type": "integer", "minimum": 0}
	identity := obj(schema{"profile": str, "mode": enum("auto", "user", "bot")})
	session := schema{"type": "string", "minLength": 1, "description": "同一身份下的检索会话 ID。"}
	view := schema{"type": "string", "enum": []string{"compact", "full", "debug"}, "description": "compact 精简输出，full 保留业务结果，debug 含执行细节。省略时保持原响应。"}
	refs := obj(schema{"canonical_id": str, "native_id": str, "source": str, "kind": str, "url": str, "platform": str, "scope_key": str, "provider_id": str})
	refs["anyOf"] = []schema{{"required": []string{"canonical_id"}}, {"required": []string{"native_id"}}}
	refs["description"] = "可直接使用候选的 ref。Fetch 和 Expand 在同一会话内可只传 canonical_id；Query 的容器需要 native_id。"
	projections := array(enum("head", "snippet", "summary", "structure", "content", "context", "relations", "attachments"))
	projections["minItems"] = 1
	document := obj(schema{
		"scope": enum("outline", "keyword", "section", "range"), "keyword": text,
		"start_block_id": text, "end_block_id": text, "max_depth": nonNegative,
		"context_before": nonNegative, "context_after": nonNegative,
	}, "scope")
	document["description"] = "仅限文档。outline 配合 structure；其余范围配合 content。keyword 需要关键词，section 需要起始块，range 至少需要一个端点。"
	document["oneOf"] = []schema{
		{"properties": schema{"scope": enum("outline")}},
		{"properties": schema{"scope": enum("keyword")}, "required": []string{"keyword"}},
		{"properties": schema{"scope": enum("section")}, "required": []string{"start_block_id"}},
		{"properties": schema{"scope": enum("range")}, "anyOf": []schema{{"required": []string{"start_block_id"}}, {"required": []string{"end_block_id"}}}},
	}
	items := array(obj(schema{"ref": refs, "projection": projections, "document": document}, "ref", "projection"))
	items["minItems"] = 1
	date := schema{"type": "string", "format": "date-time"}
	filters := obj(schema{
		"after": date, "before": date, "sender_ids": array(text), "person_ids": array(text), "chat_ids": array(text),
		"doc_types": array(text), "folder_tokens": array(text), "space_ids": array(text), "mine": boolean,
		"only_title": boolean, "completed": boolean, "extra": object,
	})
	filters["description"] = "person_ids 用于会议、妙记、日程和任务，sender_ids 用于消息。检查每个来源 filters.ignored 中未执行的条件。"
	sources := array(s.sourceSchema(kernel.OpSearch))
	budget := obj(schema{"deadline_ms": positive, "max_calls": positive, "max_pages_per_source": positive, "max_fetches": positive, "max_expanded_nodes": positive, "max_bytes": positive})
	search := obj(schema{
		"query": text, "sources": sources, "source_queries": schema{"type": "object", "additionalProperties": str},
		"filters": filters, "identity": identity, "session_id": session, "limit": bounded(1, 200), "limit_per_source": bounded(1, 100),
		"budget": budget, "strategy": object, "view": view,
	}, "query")
	queryFilter := schema{"type": "object", "description": "tasks 用 query、completed、assignee；base 用 keyword 和 search_field；sheets 用 find、sheet_id、regex；messages 用 order，会话还可传 after、before。"}
	queryFilter["properties"] = schema{
		"query": str, "completed": boolean, "assignee": text, "keyword": text, "search_field": text,
		"find": text, "sheet_id": text, "regex": boolean, "order": enum("asc", "desc"), "after": date, "before": date,
	}
	query := obj(schema{"source": s.sourceSchema(kernel.OpQuery), "container": refs, "filter": queryFilter,
		"sort":  array(obj(schema{"field": text, "order": enum("asc", "desc")}, "field")),
		"limit": positive, "cursor": str, "identity": identity, "session_id": session, "budget": budget, "view": view}, "source")
	workflow := func(isResearch bool) schema {
		params := schema{"query": text, "sources": sources, "filters": filters, "identity": identity, "limit": positive, "fetch_top_k": bounded(1, 20), "budget": budget, "view": view}
		params["fetch_related"] = schema{"type": "integer", "minimum": 0, "maximum": research.MaxRelatedReads, "default": 0, "description": "深读时可额外补读一跳关联妙记摘要或消息中的文档。只读取允许的来源，指定过滤条件时仅限本轮候选。"}
		if isResearch {
			params["deep"] = schema{"type": "boolean", "default": true, "description": "设为 false 只返回候选，不再补读正文。"}
		}
		return obj(params, "query")
	}

	list := func(item schema) schema { return schema{"type": []string{"array", "null"}, "items": item} }
	candidates := list(schema{"type": "object", "required": []string{"ref", "title", "projection", "available_projection"}, "properties": schema{"ref": object, "title": str, "snippet": str, "projection": array(str), "available_projection": array(str)}})
	runs := list(schema{"type": "object", "required": []string{"source", "status"}, "properties": schema{"source": str, "status": str, "filters": object, "error": object}})
	searchOut := resultSchema(schema{"session_id": str, "query": str, "candidates": candidates, "partial": boolean, "sources": runs, "continuations": list(object), "stats": object, "budget": object}, "session_id", "candidates", "sources", "partial")
	researchOut := resultSchema(schema{
		"session_id": str, "planner": str, "plan": object, "plan_result": object, "summary": str, "partial": boolean, "warnings": list(str), "errors": object, "budget": object,
		"candidates": candidates, "sources": runs, "candidate_pack": object, "artifact_pack": object, "events": list(object),
		"related_reads": list(schema{"type": "object", "required": []string{"from_id", "relation", "to_id"}, "properties": schema{"from_id": str, "relation": str, "to_id": str, "error": object, "cached": boolean}}),
		"evidence_pack": schema{"type": "object", "required": []string{"session_id", "evidence"}, "properties": schema{
			"session_id": str, "evidence": list(schema{"type": "object", "required": []string{"id", "quote", "source_ref", "source_span"}}),
		}},
	}, "planner", "summary", "evidence_pack")
	makeTool := func(name, title, description string, input, output schema) tool {
		return tool{Name: "feishu_" + name, Title: title, Description: description, InputSchema: input, OutputSchema: output, Annotations: schema{"readOnlyHint": true}}
	}
	return []tool{
		makeTool("search", "飞书多源搜索", "并发搜索，按相关度返回候选、来源状态、游标和会话 ID。用 view=compact 精简结果，按需读取正文。", search, searchOut),
		makeTool("continue", "继续搜索分页", "继续会话中最近一次搜索。结构化查询请用原查询和 cursor 翻页。",
			obj(schema{"session_id": session, "sources": sources, "max_additional_pages": bounded(1, 5), "identity": identity, "view": view}, "session_id"), searchOut),
		makeTool("query", "结构化查询和消息历史", "查询任务、Base 记录、表格单元格或消息。消息按 container.kind 和 native_id 读取，chat 对应 oc_，message 对应 om_，thread 对应 omt_。后两种读取话题回复。", query,
			resultSchema(schema{"session_id": str, "source": str, "candidates": candidates, "source_run": object, "budget": object, "continuation": schema{"type": []string{"object", "null"}}}, "session_id", "source", "source_run", "candidates")),
		makeTool("fetch", "读取选定对象", "使用候选或关联对象的 ref 批量补读。view=compact 省略元数据里的重复正文。context 只含所属会话等元数据，实际聊天记录用 feishu_query。文档可以按目录、关键词、章节或块范围读取。",
			obj(schema{"session_id": session, "identity": identity, "items": items, "budget": budget, "view": view}, "items"),
			resultSchema(schema{"session_id": str, "partial": boolean, "budget": object, "items": list(schema{"type": "object", "required": []string{"ref"}, "properties": schema{"artifact": object, "error": object, "cached": boolean, "shared": boolean}})}, "session_id", "items", "partial")),
		makeTool("expand", "展开对象关系", "从会议查妙记，或从消息找关联文档和群。默认一跳，最多两跳。",
			obj(schema{"session_id": session, "identity": identity, "ref": refs, "relations": array(str), "max_depth": bounded(1, 2), "budget": budget}, "ref"),
			resultSchema(schema{"session_id": str, "relations": list(object), "partial": boolean}, "session_id", "relations", "partial")),
		makeTool("resolve", "查找人员引用", "按姓名等关键词搜索人员并返回匹配的 ObjectRef。内置后端只支持 people。",
			obj(schema{"source": s.sourceSchema(kernel.OpResolve), "text": text, "kind": str, "identity": identity, "limit": positive}, "text"),
			resultSchema(schema{"refs": list(object)}, "refs")),
		makeTool("research", "有界深度检索", "按计划搜索并提取可引用证据。deep=false 仅找候选；view=compact 保留证据、摘要、来源状态和告警。", workflow(true), researchOut),
		makeTool("ask", "基于证据问答", "先深读，再由已启用的 Answerer 依据证据回答。未启用时返回 unsupported，可改用 feishu_research。", workflow(false),
			resultSchema(schema{"research": researchOut, "answer": schema{"type": "object", "required": []string{"text", "partial"}, "properties": schema{"text": str, "claims": list(object), "citations": list(object)}}, "answerer": str, "partial": boolean, "warnings": list(str)}, "research", "answer", "answerer", "partial")),
		makeTool("get_session", "读取检索会话", "读取同一身份下的检索记录。view=compact 省略正文和执行事件，保留已读对象索引。",
			obj(schema{"session_id": session, "identity": identity, "view": view}, "session_id"),
			resultSchema(schema{"id": str, "candidates": candidates, "artifacts": list(object), "relations": list(object), "source_runs": runs, "events": list(object), "budget": object}, "id", "candidates", "artifacts")),
		makeTool("capabilities", "查看检索能力", "查看后端、可用操作、支持的身份与内容类型。probe=true 重新探测命令兼容性。",
			obj(schema{"identity": identity, "probe": boolean}), resultSchema(schema{"generated_at": str, "providers": list(object)}, "generated_at", "providers")),
	}
}
