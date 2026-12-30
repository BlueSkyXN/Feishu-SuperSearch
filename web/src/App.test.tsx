import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import axe from "axe-core";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "./App";
import { askResult, candidate, capabilities, evidence, health, researchResult, searchResult } from "./test/fixtures";

function response(body: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  } as Response;
}

function installFetchRouter(overrides: Record<string, unknown> = {}) {
  const routes: Record<string, unknown> = {
    "GET /v1/health": health,
    "GET /v1/capabilities": capabilities,
    "GET /v1/sessions?view=compact": { sessions: [] },
    ...overrides,
  };
  const mock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input.toString();
    const path = url.replace(/^https?:\/\/[^/]+/, "");
    const method = init?.method || "GET";
    const key = `${method} ${path}`;
	if (!(key in routes)) return response({ error: { message: `No mock for ${key}` } }, 500);
	const route = routes[key];
	if (typeof route === "function") return (route as (init?: RequestInit) => Response | Promise<Response>)(init);
	return response(route);
  });
  vi.stubGlobal("fetch", mock);
  return mock;
}

async function waitForBootstrap() {
  await screen.findAllByText("mock · memory");
  await waitFor(() => expect(screen.getByLabelText("文档")).toBeChecked());
}

describe("SuperFeishuSearch web app", () => {
  beforeEach(() => {
    installFetchRouter();
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("renders the local safety boundary and passes a basic axe scan", async () => {
    const { container } = render(<App />);
    await waitForBootstrap();
    expect(screen.getByText("仅限本机回环访问")).toBeVisible();
    expect(screen.getByRole("heading", { name: "运行时与 Doctor" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "Session 历史" })).toBeVisible();

    const scan = await axe.run(container);
    expect(scan.violations.map((violation) => violation.id)).toEqual([]);
  }, 10_000);

  it("runs Search, reports partial sources, and previews an artifact", async () => {
    installFetchRouter({
      "POST /v1/search": searchResult,
      "POST /v1/fetch": {
        session_id: searchResult.session_id,
        partial: false,
        items: [
          {
            ref: candidate.ref,
            artifact: {
              ref: candidate.ref,
              projection: ["content"],
              chunks: [{ id: "chunk-1", kind: "text", text: "测试环境交付延迟三天。" }],
            },
          },
        ],
      },
    });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();

    await user.type(screen.getByLabelText("问题或关键词"), "A 项目延期");
    await user.click(screen.getByRole("button", { name: "开始搜索" }));

    expect(await screen.findByText("A 项目复盘")).toBeVisible();
    expect(screen.getByText("结果为部分成功")).toBeVisible();
    expect(screen.getByText("缺少消息读取权限")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "读取预览" }));
    expect(await screen.findByText("测试环境交付延迟三天。")).toBeVisible();
  });

  it("keeps partial minute todos readable without inventing a completion state", async () => {
    installFetchRouter({
      "POST /v1/search": searchResult,
      "POST /v1/fetch": {
        items: [{
          error: { message: "缺少逐字稿" },
          artifact: {
            projection: ["summary"],
            summary: { todos: [
              { content: "复核里程碑", assignees: ["张三", "王五"] },
              { text: "确认清单", assignee: "李四", due: "周五", completed: false },
            ] },
          },
        }],
      },
    });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();
    await user.type(screen.getByLabelText("问题或关键词"), "评审会");
    await user.click(screen.getByRole("button", { name: "开始搜索" }));
    await user.click(await screen.findByRole("button", { name: "读取预览" }));
    expect(await screen.findByText("缺少逐字稿")).toBeVisible();
    expect(screen.getByText("复核里程碑（负责人：张三、王五）")).toBeVisible();
    expect(screen.getByText("确认清单（负责人：李四，截止：周五，未完成）")).toBeVisible();
    expect(screen.queryByText("该对象没有返回可预览的正文。")).not.toBeInTheDocument();
  });

  it("does not reopen a closed preview when the old response arrives", async () => {
    let release!: (r: Response) => void;
    const late = new Promise<Response>((resolve) => { release = resolve; });
    const fetch = installFetchRouter({ "POST /v1/search": searchResult, "POST /v1/fetch": () => late });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();
    await user.type(screen.getByLabelText("问题或关键词"), "旧结果");
    await user.click(screen.getByRole("button", { name: "开始搜索" }));
    await user.click(await screen.findByRole("button", { name: "读取预览" }));
    await user.click(screen.getByRole("button", { name: "关闭预览" }));
    await act(async () => release(response({ items: [{ artifact: { chunks: [{ text: "迟到的正文" }] } }] })));
    expect(screen.queryByText("迟到的正文")).not.toBeInTheDocument();
    expect(fetch.mock.calls.find(([url]) => url === "/v1/fetch")?.[1]?.signal?.aborted).toBe(true);
    expect(screen.getByRole("button", { name: "读取预览" })).toBeEnabled();
  });

  it("does not replace current candidates with a cancelled page", async () => {
    let release!: (r: Response) => void;
    const late = new Promise<Response>((resolve) => { release = resolve; });
    const fetch = installFetchRouter({
      "POST /v1/search": { ...searchResult, continuations: [{ source: "docs", cursor: "next", has_more: true }] },
      "POST /v1/search/continue": () => late,
    });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();
    await user.type(screen.getByLabelText("问题或关键词"), "项目");
    await user.click(screen.getByRole("button", { name: "开始搜索" }));
    await user.click(await screen.findByRole("button", { name: /继续上次搜索，加载文档的下一页/ }));
    await user.click(screen.getByRole("button", { name: "取消" }));
    await act(async () => release(response({ ...searchResult, candidates: [{ ...candidate, title: "已取消的下一页" }] })));
    expect(screen.queryByText("已取消的下一页")).not.toBeInTheDocument();
    expect(screen.getByText(candidate.title)).toBeVisible();
    expect(fetch.mock.calls.find(([url]) => url === "/v1/search/continue")?.[1]?.signal?.aborted).toBe(true);
    expect(screen.getByRole("button", { name: /继续上次搜索/ })).toBeEnabled();
  });

  it("shows and continues only the saved sources with more pages, independently of new search selections", async () => {
    const snapshot = {
      id: "rs_saved", created_at: "2026-07-30T00:00:00Z", request: { query: "已保存的查询" },
      candidates: [candidate, { ...candidate, title: "上次遗留对象", ref: { ...candidate.ref, canonical_id: "older" } }],
      latest_search_candidate_ids: [candidate.ref.canonical_id],
      frontiers: {
        docs: { source: "docs", cursor: "unused", has_more: false },
        minutes: { source: "minutes", cursor: "", has_more: true },
        // 游标由后端解释，非空字符串按原值保留。
        messages: { source: "messages", cursor: "0", has_more: true },
        tasks: { source: "tasks", cursor: "  ", has_more: true },
      },
    };
    const fetch = installFetchRouter({
      "GET /v1/sessions?view=compact": { sessions: [{ id: snapshot.id, created_at:snapshot.created_at, query:snapshot.request.query, candidate_count:1 }] },
      "GET /v1/sessions/rs_saved?view=compact": snapshot,
      "POST /v1/search/continue": {
        ...searchResult,
        candidates: [{ ...candidate, title: "已恢复的下一页" }],
        continuations: [{ source: "minutes", cursor: "", has_more: true }],
      },
      "POST /v1/search": searchResult,
    });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();
    await user.click(screen.getByLabelText("消息"));
    await user.click(await screen.findByRole("button", { name: /^已保存的查询/ }));
    expect(await screen.findByText(candidate.title)).toBeVisible();
    expect(screen.queryByText("上次遗留对象")).not.toBeInTheDocument();
    expect(screen.getByRole("group", { name: "新搜索的来源" })).toBeVisible();
    expect(screen.getByLabelText("文档")).toBeChecked();
    expect(screen.getByLabelText("消息")).not.toBeChecked();
    const next = screen.getByRole("button", { name: "继续上次搜索，加载消息、任务的下一页" });
    expect(next).toBeVisible();
    next.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByText("已恢复的下一页")).toBeVisible();
    expect(screen.queryByRole("button", { name: /继续上次搜索/ })).not.toBeInTheDocument();
    const body = (path: string) => JSON.parse(String(fetch.mock.calls.find(([url]) => url === path)?.[1]?.body));
    expect(body("/v1/search/continue")).toEqual({ session_id: snapshot.id, sources: ["messages", "tasks"], max_additional_pages: 1 });
    await user.click(screen.getByRole("button", { name: "开始搜索" }));
    expect(body("/v1/search").sources).toEqual(["docs"]);
  });

  it("renders Research evidence with a source citation", async () => {
    installFetchRouter({ "POST /v1/research": researchResult });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();

    await user.click(screen.getByRole("radio", { name: /深度检索/ }));
    await user.type(screen.getByLabelText("问题或关键词"), "A 项目为什么延期");
    await user.click(screen.getByRole("button", { name: "开始深度检索" }));

    expect(await screen.findByText(researchResult.summary)).toBeVisible();
    expect(screen.getByText("ev_a-project-delay")).toBeVisible();
    expect(screen.getByRole("link", { name: /文档/ })).toHaveAttribute("href", "https://example.invalid/doc-1");
  });

  it("only reads related material on request and links the resulting evidence to the original hit", async () => {
    const root = { ...candidate.ref, kind: "message", canonical_id: "feishu:mock:message:om_example", native_id: "om_example", source: "messages", url: "" };
    const linked = {
      ...researchResult,
      candidate_pack: {
        ...researchResult.candidate_pack,
        candidates: [{ ...candidate, ref: root, kind: "message", source: "messages", title: "项目讨论群" }],
        sources: [{ ...searchResult.sources[0], status: "empty", hit_count: 0 }],
      },
      artifact_pack: { ...researchResult.artifact_pack, related_reads: [{ relation: "message.links_to_document", from_id: root.canonical_id, to_id: candidate.ref.canonical_id }] },
      evidence_pack: { ...researchResult.evidence_pack, evidence: [{ ...evidence, source_ref: root, id: "ev_root", quote: "详见项目计划" }, evidence] },
    };
    const fetch = installFetchRouter({ "POST /v1/research": linked, "POST /v1/ask": askResult });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();
    expect(screen.queryByLabelText("关联补读")).not.toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: /深度检索/ }));
    const limit = screen.getByLabelText("关联补读");
    expect(limit).toHaveValue("0");
    expect(screen.getByLabelText("初次读取")).toHaveValue("8");
    await user.selectOptions(screen.getByLabelText("初次读取"), "1");
    await user.selectOptions(limit, "2");
    await user.type(screen.getByLabelText("问题或关键词"), "项目讨论群");
    await user.click(screen.getByRole("button", { name: "开始深度检索" }));
    const trace = await screen.findByRole("list", { name: "关联补读记录" });
    expect(trace).toHaveTextContent("项目讨论群");
    expect(screen.getByText("搜索 0 条 · 补读 1 份")).toBeVisible();
    expect(screen.getByRole("link", { name: "项目讨论群" })).toHaveAttribute("href", "#evidence-ev_root");
    expect(screen.getByRole("link", { name: "文档正文" })).toHaveAttribute("href", "#evidence-" + evidence.id);
    const body = (path: string) => JSON.parse(String(fetch.mock.calls.find(([url]) => url === path)?.[1]?.body));
    expect(body("/v1/research")).toMatchObject({ fetch_top_k: 1, fetch_related: 2 });

    await user.click(screen.getByLabelText("消息"));
    expect(limit).toBeDisabled();
    expect(limit).toHaveValue("0");
    await user.click(screen.getByRole("radio", { name: /AI 问答/ }));
    await user.click(screen.getByRole("button", { name: "开始AI 问答" }));
    await screen.findByText(askResult.answer.text);
    expect(body("/v1/ask")).not.toHaveProperty("fetch_related");
    expect(screen.queryByRole("list", { name: "关联补读记录" })).not.toBeInTheDocument();
  });

  it("shows a server progress event before the Research result", async () => {
	let releaseResult!: () => void;
	const gate = new Promise<void>((resolve) => { releaseResult = resolve; });
	installFetchRouter({
	  "POST /v1/research": () => {
		const chunks = [
		  new TextEncoder().encode('event: progress\ndata: {"type":"progress","phase":"planning","message":"服务端正在规划","time":"2026-07-29T00:00:00Z"}\n\n'),
		  new TextEncoder().encode(`event: result\ndata: ${JSON.stringify(researchResult)}\n\n`),
		];
		let index = 0;
		return {
		  ok: true,
		  status: 200,
		  headers: new Headers({ "Content-Type": "text/event-stream" }),
		  body: {
			getReader: () => ({
			  read: async () => {
				if (index === 1) await gate;
				return index < chunks.length
				  ? { value: chunks[index++], done: false }
				  : { value: undefined, done: true };
			  },
			}),
		  },
		} as unknown as Response;
	  },
	});
	const user = userEvent.setup();
	render(<App />);
	await waitForBootstrap();
	await user.click(screen.getByRole("radio", { name: /深度检索/ }));
	await user.type(screen.getByLabelText("问题或关键词"), "A 项目为什么延期");
	await user.click(screen.getByRole("button", { name: "开始深度检索" }));
	expect((await screen.findAllByText("服务端正在规划")).length).toBeGreaterThan(0);
	releaseResult();
	expect(await screen.findByText(researchResult.summary)).toBeVisible();
  });

  it("renders Ask claims and citations when AI Answer is enabled", async () => {
    installFetchRouter({ "POST /v1/ask": askResult });
    const user = userEvent.setup();
    render(<App />);
    await waitForBootstrap();

    await user.click(screen.getByRole("radio", { name: /AI 问答/ }));
    await user.type(screen.getByLabelText("问题或关键词"), "A 项目为什么延期");
    await user.click(screen.getByRole("button", { name: "开始AI 问答" }));

    expect(await screen.findByText(askResult.answer.text)).toBeVisible();
    expect(screen.getByText("测试环境晚交付三天")).toBeVisible();
    expect(screen.getAllByText(evidence.id).length).toBeGreaterThan(0);
    const refs = screen.getAllByRole("link", { name: "定位证据 1" });
    expect(refs).toHaveLength(2);
    for (const ref of refs) expect(ref).toHaveAttribute("href", "#evidence-" + evidence.id);
    expect(screen.getByRole("link", { name: "查看来源" })).toBeVisible();
  });
});
