package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	appcore "github.com/BlueSkyXN/Feishu-SuperSearch/internal/app"
	askcore "github.com/BlueSkyXN/Feishu-SuperSearch/internal/ask"
	"github.com/BlueSkyXN/Feishu-SuperSearch/internal/research"
	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
	"github.com/BlueSkyXN/Feishu-SuperSearch/planner"
)

const (
	ServerName         = "super-feishu-search"
	ProtocolVersion    = "2025-11-25"
	serverInstructions = "优先用 feishu_search 查找候选，按需把 session_id 和选中的 ref 交给 feishu_fetch。用 feishu_query 读取指定会话或话题的消息。需要可引用证据时调用 feishu_research，只看候选可传 deep=false。支持 view 的工具建议先用 compact。"
)

type Server struct {
	App     *appcore.App
	Version string
}

type Option func(*Server)

func WithVersion(version string) Option {
	return func(server *Server) {
		server.Version = strings.TrimSpace(version)
	}
}

func New(a *appcore.App, options ...Option) *Server {
	server := &Server{App: a, Version: "dev"}
	for _, option := range options {
		option(server)
	}
	return server
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}
type tool struct {
	Name         string         `json:"name"`
	Title        string         `json:"title,omitempty"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	Annotations  map[string]any `json:"annotations,omitempty"`
}
type toolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	// Meta is the request metadata reserved by MCP (for example progressToken).
	// It is accepted and ignored so that clients sending it are not rejected.
	Meta json.RawMessage `json:"_meta,omitempty"`
}

// maxConcurrentToolCalls bounds the tools/call requests that run at once. Each
// call bounds its own upstream concurrency; this keeps a client that pipelines
// many calls from multiplying it without limit.
const maxConcurrentToolCalls = 4

// Serve reads newline-delimited JSON-RPC messages from in and writes responses
// to out. Requests other than tools/call finish immediately and are answered
// in order. Each tools/call runs in its own goroutine so that a long research
// call does not block later requests, and notifications/cancelled (or
// $/cancelRequest) cancels it; a cancelled call gets no response, as the MCP
// specification asks. At end of input Serve waits for running calls.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	if s.App == nil {
		return fmt.Errorf("mcp app is nil")
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	w := newResponseWriter(out)
	calls := &callTracker{calls: map[string]*runningCall{}}
	slots := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup
	for scanner.Scan() {
		if w.failed() != nil {
			break
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			w.write(response{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error", Data: err.Error()}})
			continue
		}
		if id, ok := cancelledRequestKey(req); ok {
			calls.cancel(id)
		}
		// Notifications intentionally have no response.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		if req.Method != "tools/call" {
			result, rerr := s.handle(ctx, req)
			w.write(newResponse(req.ID, result, rerr))
			continue
		}
		callCtx, cancel := context.WithCancel(ctx)
		key := requestKey(req.ID)
		call := calls.start(key, cancel)
		wg.Add(1)
		go func(req request) {
			defer wg.Done()
			defer calls.finish(key, call)
			defer cancel()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-callCtx.Done():
				if !call.cancelledByClient() {
					w.write(newResponse(req.ID, nil, &rpcError{Code: -32603, Message: "server is shutting down"}))
				}
				return
			}
			result, rerr := s.handle(callCtx, req)
			if call.cancelledByClient() {
				return
			}
			w.write(newResponse(req.ID, result, rerr))
		}(req)
	}
	wg.Wait()
	if err := w.failed(); err != nil {
		return err
	}
	return scanner.Err()
}

func newResponse(id json.RawMessage, result any, rerr *rpcError) response {
	resp := response{JSONRPC: "2.0", ID: id, Result: result}
	if rerr != nil {
		resp.Result = nil
		resp.Error = rerr
	}
	return resp
}

func (s *Server) handle(ctx context.Context, req request) (any, *rpcError) {
	if req.JSONRPC != "2.0" {
		return nil, &rpcError{Code: -32600, Message: "invalid request: jsonrpc must be 2.0"}
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return nil, &rpcError{Code: -32602, Message: "invalid initialize params"}
			}
		}
		// MCP version negotiation requires the server to return a version it
		// actually supports. Never echo an arbitrary client value.
		return s.serverInfo(), nil
	case "server/discover":
		return s.serverInfo(), nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": s.tools()}, nil
	case "tools/call":
		var call toolCall
		if err := decodeStrict(req.Params, &call); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid tools/call params", Data: err.Error()}
		}
		value, err := s.callTool(ctx, call)
		if err != nil {
			detail := kernel.DetailFromError(err)
			return toolResult(map[string]any{"ok": false, "error": detail}, true), nil
		}
		return toolResult(value, false), nil
	case "notifications/initialized", "notifications/cancelled", "$/cancelRequest":
		return map[string]any{}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
}

func toolResult(value any, isError bool) map[string]any {
	// MCP 同时提供 JSON 与兼容旧客户端的文本。复用同一份编码，避免重复序列化、
	// 深层缩进和把文档 XML 标签转义为多字节的 Unicode 序列。
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		isError = true
		buf.Reset()
		_ = enc.Encode(map[string]any{"ok": false, "error": kernel.NewError(kernel.ErrInternal, "工具结果无法编码为 JSON")})
	}
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}, "structuredContent": json.RawMessage(raw), "isError": isError}
}

func (s *Server) serverInfo() map[string]any {
	return map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      map[string]any{"name": ServerName, "version": s.Version},
		"instructions":    serverInstructions,
	}
}

func (s *Server) callTool(ctx context.Context, call toolCall) (any, error) {
	switch call.Name {
	case "feishu_search":
		var req struct {
			kernel.SearchRequest
			View view `json:"view"`
		}
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, Message: err.Error()}
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		return req.View.render(s.App.Engine.Search(ctx, s.App.ApplyDefaults(req.SearchRequest)))
	case "feishu_continue":
		var req struct {
			kernel.ContinueRequest
			View view `json:"view"`
		}
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		return req.View.render(s.App.Engine.Continue(ctx, req.ContinueRequest))
	case "feishu_query":
		var req struct {
			kernel.QueryRequest
			View view `json:"view"`
		}
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		return req.View.render(s.App.Engine.Query(ctx, req.QueryRequest))
	case "feishu_fetch":
		var req struct {
			kernel.FetchBatchRequest
			View view `json:"view"`
		}
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		return req.View.render(s.App.Engine.Fetch(ctx, req.FetchBatchRequest))
	case "feishu_expand":
		var req kernel.ExpandRequest
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		return s.App.Engine.Expand(ctx, req)
	case "feishu_resolve":
		var req kernel.ResolveRequest
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		refs, err := s.App.Engine.Resolve(ctx, req)
		return map[string]any{"refs": refs}, err
	case "feishu_research":
		var req struct {
			planner.UserRequest
			View view `json:"view"`
		}
		req.Deep = true
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		service := research.Service{Kernel: s.App.Engine, Planner: s.App.Planner, Reranker: s.App.Reranker}
		return req.View.render(service.Run(ctx, research.Request{UserRequest: req.UserRequest}))
	case "feishu_ask":
		var req struct {
			planner.UserRequest
			View view `json:"view"`
		}
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		req.Deep = true
		service := askcore.Service{Research: research.Service{Kernel: s.App.Engine, Planner: s.App.Planner, Reranker: s.App.Reranker}, Answerer: s.App.Answerer}
		return req.View.render(service.Run(ctx, askcore.Request{UserRequest: req.UserRequest}))
	case "feishu_get_session":
		var req struct {
			SessionID string          `json:"session_id"`
			Identity  kernel.Identity `json:"identity"`
			View      view            `json:"view"`
		}
		if err := decodeStrict(call.Arguments, &req); err != nil {
			return nil, err
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		return req.View.render(s.App.Engine.Session(ctx, req.SessionID, req.Identity))
	case "feishu_capabilities":
		var req kernel.CapabilityRequest
		if len(bytes.TrimSpace(call.Arguments)) > 0 {
			if err := decodeStrict(call.Arguments, &req); err != nil {
				return nil, err
			}
		}
		resolvedIdentity, identityErr := s.App.RequestIdentity(req.Identity)
		if identityErr != nil {
			return nil, identityErr
		}
		req.Identity = resolvedIdentity
		return s.App.Engine.Capabilities(ctx, req)
	default:
		return nil, &kernel.ErrorDetail{Type: kernel.ErrUnsupported, Message: "unknown tool: " + call.Name}
	}
}

func decodeStrict(raw json.RawMessage, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, Message: "invalid tool arguments: " + err.Error()}
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return &kernel.ErrorDetail{Type: kernel.ErrInvalidRequest, Message: "tool arguments must contain exactly one JSON value"}
	}
	return nil
}

func obj(properties map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}
