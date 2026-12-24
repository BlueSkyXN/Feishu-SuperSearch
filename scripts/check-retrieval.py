#!/usr/bin/env python3
"""用离线演示数据核对 MCP 返回体大小、证据和引用。"""

import json
import os
from pathlib import Path
import subprocess
import sys


DEMO = Path(__file__).resolve().parents[1] / "config.demo.json"


def check(ok, message):
    if not ok:
        raise AssertionError(message)


def call(binary, name, **args):
    # 各次调用使用独立的内存会话，避免缓存、合并在途请求或用户配置影响对照结果。
    messages = [
        {"jsonrpc": "2.0", "id": 1, "method": "initialize",
         "params": {"protocolVersion": "2025-11-25", "capabilities": {},
                    "clientInfo": {"name": "retrieval-check", "version": "1"}}},
        {"jsonrpc": "2.0", "method": "notifications/initialized"},
        {"jsonrpc": "2.0", "id": 2, "method": "tools/call",
         "params": {"name": "feishu_" + name, "arguments": args}},
    ]
    payload = "".join(json.dumps(row) + "\n" for row in messages).encode()
    process = subprocess.run(
        [binary, "--config", str(DEMO), "mcp"], input=payload, stdout=subprocess.PIPE,
        env={key: val for key, val in os.environ.items() if not key.startswith("SFS_")},
        timeout=20, check=True,
    )
    init, line = process.stdout.splitlines(keepends=True)
    check("serverInfo" in json.loads(init)["result"], "MCP 初始化失败")
    response = json.loads(line)
    check(response["id"] == 2 and "result" in response, f"{name} 缺少 MCP 响应")
    result = response["result"]
    data = result["structuredContent"]
    check(not result["isError"], f"{name} 失败：{data.get('error')}")
    check(json.loads(result["content"][0]["text"]) == data, f"{name} 两种返回内容不一致")
    return data, len(line)


def evidence(result):
    pack = result.get("research", result)["evidence_pack"]
    return {row["id"]: row for row in pack["evidence"] or []}


def cited_ids(result):
    rows = evidence(result)
    cites = result["answer"]["citations"]
    for cite in cites:
        source = rows[cite["evidence_id"]]
        for field in ("quote", "source_ref", "url"):
            check(cite.get(field) == source.get(field), f"引用与证据的 {field} 不一致")
    ids = {cite["evidence_id"] for cite in cites}
    claims = result["answer"]["claims"]
    check(claims and all(c["evidence_ids"] and set(c["evidence_ids"]) <= ids for c in claims),
          "结论缺少可追溯引用")
    return ids


def compare_views(binary):
    for tool in ("search", "research", "ask"):
        original, before = call(binary, tool, query="A 项目")
        compact, after = call(binary, tool, query="A 项目", view="compact")
        if tool == "search":
            refs = [row["ref"] for row in original["candidates"]]
            check(refs and refs == [row["ref"] for row in compact["candidates"]], "候选或顺序不一致")
        else:
            check(evidence(original) and evidence(original) == evidence(compact),
                  f"{tool} 精简视图修改了证据")
            if tool == "ask":
                check(cited_ids(original) == cited_ids(compact) and original["answer"] == compact["answer"],
                      "精简视图修改了回答或引用")
        check(after < before, f"{tool} 精简响应未缩小")
        print(f"MCP {tool}: {before} -> {after} bytes ({1 - after / before:.1%} smaller)")


def check_reads(binary):
    for query, sources, relation, quote in [
        ("评审会", ["meetings", "minutes"], "meeting.has_minute", "最终决策由张三确认"),
        ("讨论群", ["messages", "docs"], "message.links_to_document", "实际周四完成"),
    ]:
        args = dict(query=query, sources=sources, fetch_top_k=1, view="compact")
        shallow, _ = call(binary, "research", **args, deep=False)
        check(shallow["candidates"] and not evidence(shallow) and shallow["budget"]["fetches_used"] == 0,
              f"{query} 浅检索不应读取正文")
        first, _ = call(binary, "research", **args)
        check(first["budget"]["fetches_used"] == 1 and not first.get("related_reads")
              and all(quote not in row["quote"] for row in evidence(first).values()),
              f"{query} 原始命中已包含补读目标，需更新对照样例")
        linked, _ = call(binary, "ask", **args, fetch_related=1)
        research = linked["research"]
        read, = research["related_reads"]
        check(not linked["partial"] and research["budget"]["fetches_used"] == 2
              and read["relation"] == relation and read["from_id"] == shallow["candidates"][0]["ref"]["canonical_id"],
              f"{query} 关联路径或预算不正确")
        cited = cited_ids(linked)
        check(any(key in cited and row["source_ref"]["canonical_id"] == read["to_id"] and quote in row["quote"]
                  for key, row in evidence(linked).items()), f"{query} 未引用关联证据")
        limited, _ = call(binary, "research", **args, fetch_related=1, budget={"max_fetches": 1})
        check(limited["partial"] and limited["related_reads"][0]["error"]["type"] == "budget_exhausted"
              and evidence(first) == evidence(limited), f"{query} 超出预算或丢失已读证据")
    empty, _ = call(binary, "ask", query="unmatched-offline-example", sources=["docs"], view="compact")
    check(empty["answer"].get("refused") and not empty["answer"].get("citations") and not evidence(empty),
          "无证据时应拒答且不生成引用")
    print("MCP shallow, related, capped and empty-result checks passed.")


if __name__ == "__main__":
    executable = Path(sys.argv[1]).resolve()
    compare_views(executable)
    check_reads(executable)
