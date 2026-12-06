// Package mcp 是外部 MCP Server 的适配器（Streamable HTTP / JSON-RPC 2.0）。
//
// 三条安全底线（都在这一层，不依赖调用方自觉）：
//  1. 出站只能经 guardTransport：DNS 解析后逐 IP 校验，私网/回环/链路本地/云元数据一律拒绝；
//  2. 工具名统一 `mcp:<server>.<tool>`，全部 Untrusted，未显式声明 readOnlyHint 一律当写工具；
//  3. 响应体硬上限 2MB + 显式 timeout：外部服务的恶意/故障响应不能拖垮本进程。
package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"staffbot/services/capability-hub/ports"
)

// 常量：外部协议的边界都在这里，不散落到业务代码。
const (
	// DefaultTimeout 是单次 RPC 的默认超时；DefaultMaxTimeout 是配置上限（防「配置成 10 分钟」）。
	DefaultTimeout    = 15 * time.Second
	DefaultMaxTimeout = 60 * time.Second
	// MaxResponseBytes 是单次响应体上限（2MB）：恶意/异常 MCP 不能把本进程撑爆。
	MaxResponseBytes = 2 << 20
	// toolCacheTTL 是 tools/list 的内存缓存（同一 server 的目录不会秒级变化）。
	toolCacheTTL = 60 * time.Second
)

// Tool 是 ports.MCPTool 的别名（适配器对外仍叫 Tool，便于阅读）。
type Tool = ports.MCPTool

// CallResult 是 ports.MCPResult 的别名。
type CallResult = ports.MCPResult

// Server 是 ports.MCPServerRef 的别名（适配器内部只看端口类型）。
type Server = ports.MCPServerRef

func serverTimeout(s ports.MCPServerRef) time.Duration {
	if s.TimeoutMS <= 0 {
		return DefaultTimeout
	}
	d := time.Duration(s.TimeoutMS) * time.Millisecond
	if d > DefaultMaxTimeout {
		return DefaultMaxTimeout
	}
	return d
}

// maxTools 是单个 server 的工具上限（防「一个 server 挂 5000 个工具」把目录撑爆）。
const maxTools = 200

// ErrBlocked 是 ports.ErrOutboundBlocked 的别名（守卫与适配器共用同一哨兵）。
var ErrBlocked = ports.ErrOutboundBlocked

// Client 是 MCP Streamable HTTP 客户端（按 server 复用；tools/list 有 TTL 缓存）。
type Client struct {
	http *http.Client
	mu   sync.Mutex
	// cache 以「endpoint|authmode」为键：同一 server 改鉴权方式后必然失效。
	cache map[string]toolCache
}

type toolCache struct {
	tools []Tool
	at    time.Time
}

// New 建立客户端。guard 为 nil 时用默认 SSRF 守卫（环境变量 allowlist）。
func New(guard *Guard) *Client {
	tr := &http.Transport{
		DialContext:           guard.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		// 不跟随重定向：跳过 SSRF 的方式之一就是 302 到内网（守卫另有 CheckRedirect，双保险）。
		DisableKeepAlives: false,
	}
	return &Client{
		http: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		cache: map[string]toolCache{},
	}
}

// Invalidate 清掉某 server 的目录缓存（配置变更后调用）。
func (c *Client) Invalidate(serverName string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.cache {
		if strings.HasPrefix(k, serverName+"|") {
			delete(c.cache, k)
		}
	}
}

// cacheKey 用「server 名 + endpoint + 鉴权方式」：改任何一项都应看到新目录。
func cacheKey(srv Server) string {
	return srv.Name + "|" + srv.Endpoint + "|" + srv.AuthMode
}

// ListTools 拉取工具目录（60s 缓存；refresh=true 强制刷新，供「测试连通」用）。
func (c *Client) ListTools(ctx context.Context, srv Server, refresh bool) ([]Tool, error) {
	key := cacheKey(srv)
	if !refresh {
		c.mu.Lock()
		if hit, ok := c.cache[key]; ok && time.Since(hit.at) < toolCacheTTL {
			tools := hit.tools
			c.mu.Unlock()
			return tools, nil
		}
		c.mu.Unlock()
	}
	raw, err := c.rpc(ctx, srv, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("tools/list 响应无法解析: %w", err)
	}
	tools := make([]Tool, 0, len(out.Tools))
	for _, t := range out.Tools {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			continue
		}
		schema := t.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		tools = append(tools, Tool{
			// 对外名字加 server 前缀：不同 server 的同名工具不会互相覆盖。
			Name:        "mcp:" + srv.Name + "." + name,
			RemoteName:  name,
			Description: strings.TrimSpace(t.Description),
			Schema:      schema,
			ReadOnly:    t.Annotations.ReadOnlyHint,
		})
		if len(tools) >= maxTools {
			break
		}
	}
	c.mu.Lock()
	c.cache[key] = toolCache{tools: tools, at: time.Now()}
	c.mu.Unlock()
	return tools, nil
}

// CallTool 调用一个工具（remoteName 是不带前缀的原名）。
func (c *Client) CallTool(ctx context.Context, srv Server, remoteName string, args []byte) (CallResult, error) {
	if strings.TrimSpace(remoteName) == "" {
		return CallResult{Content: "缺少工具名", IsError: true, Kind: "business"}, nil
	}
	params := map[string]any{"name": remoteName}
	if len(args) > 0 {
		var parsed map[string]any
		if err := json.Unmarshal(args, &parsed); err != nil {
			return CallResult{Content: "参数不是合法 JSON 对象", IsError: true, Kind: "business"}, nil
		}
		params["arguments"] = parsed
	} else {
		params["arguments"] = map[string]any{}
	}
	raw, err := c.rpc(ctx, srv, "tools/call", params)
	if err != nil {
		return CallResult{}, Classify(err)
	}
	// 结果是 MCP 的 content[] 数组：只取 text 片段拼成一段（图片/资源留 D3）。
	var out struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return CallResult{Content: "tools/call 响应无法解析", IsError: true, Kind: "fatal"}, nil
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" && c.Text != "" {
			b.WriteString(c.Text)
			b.WriteString("\n")
		}
	}
	text := strings.TrimRight(b.String(), "\n")
	if out.IsError {
		// 工具自己报的错属于业务观察（模型可自愈），不是传输故障。
		return CallResult{Content: text, IsError: true, Kind: "business"}, nil
	}
	if text == "" {
		text = "（工具返回空结果）"
	}
	return CallResult{Content: text, IsError: false, Kind: ""}, nil
}

// rpc 是一次 JSON-RPC 2.0 调用：initialize → notifications/initialized → method。
// Streamable HTTP 是「无状态 POST」，所以每次都要带 initialize 的会话语义（MCP 规范允许省略 session id）。
func (c *Client) rpc(ctx context.Context, srv Server, method string, params any) (json.RawMessage, error) {
	if strings.TrimSpace(srv.Endpoint) == "" {
		return nil, errors.New("MCP endpoint 为空")
	}
	if _, err := c.call(ctx, srv, 1, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "staffbot", "version": "1"},
	}); err != nil {
		return nil, err
	}
	// notifications/initialized 是通知（无 id、无响应），失败可忽略。
	_, _ = c.call(ctx, srv, 0, "notifications/initialized", map[string]any{})
	return c.call(ctx, srv, 2, method, params)
}

func (c *Client) call(ctx context.Context, srv Server, id int, method string, params any) (json.RawMessage, error) {
	cctx, cancel := context.WithTimeout(ctx, serverTimeout(srv))
	defer cancel()

	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, srv.Endpoint, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "staffbot-mcp/1")
	if srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+srv.Token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrBlocked) || strings.Contains(err.Error(), ErrBlocked.Error()) {
			return nil, ErrBlocked
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &statusError{code: resp.StatusCode, msg: "MCP 拒绝访问（鉴权失败）"}
	}
	if resp.StatusCode >= 300 {
		return nil, &statusError{code: resp.StatusCode, msg: "MCP 返回 " + resp.Status}
	}
	// 2MB 上限：先在读之前判断声明长度，再用 LimitReader 兜住流式响应。
	if resp.ContentLength > MaxResponseBytes {
		return nil, fmt.Errorf("MCP 响应体 %d 字节超过上限 %d", resp.ContentLength, MaxResponseBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxResponseBytes {
		return nil, fmt.Errorf("MCP 响应体超过 %d 字节上限", MaxResponseBytes)
	}
	// 两种响应格式都要能处理：application/json 与 text/event-stream（data: {...}）。
	payload := pickJSONPayload(resp.Header.Get("Content-Type"), raw)
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, fmt.Errorf("MCP 响应不是合法 JSON-RPC: %w", err)
	}
	if envelope.Error != nil {
		return nil, &statusError{code: envelope.Error.Code, msg: envelope.Error.Message}
	}
	return envelope.Result, nil
}

// pickJSONPayload 从 JSON 或 SSE 里取出最后一条 JSON-RPC 消息。
func pickJSONPayload(contentType string, raw []byte) []byte {
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		// 有些服务端在 SSE 内容上错标 application/json：两种都试一次。
		if json.Valid(raw) {
			return raw
		}
	}
	var last []byte
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		chunk := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if json.Valid([]byte(chunk)) {
			last = []byte(chunk)
		}
	}
	if last != nil {
		return last
	}
	return raw
}

type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string { return e.msg }

// Classify 把适配器错误映射成四分类并包成 ports.MCPError（app 只认这个）。
func Classify(err error) error {
	if err == nil {
		return nil
	}
	r := classify(err)
	return &ports.MCPError{Kind: r.Kind, Msg: r.Content}
}

// classify 返回带内容的分类结果（适配器内部与 TestServer 共用）。
func classify(err error) CallResult {
	if err == nil {
		return CallResult{}
	}
	if errors.Is(err, ErrBlocked) {
		// SSRF 拦截是策略拒绝，不是网络抖动：重试只会再被拒一次。
		return CallResult{Content: "目标地址不被允许（SSRF 策略拒绝）", IsError: true, Kind: "auth"}
	}
	var se *statusError
	if errors.As(err, &se) {
		switch {
		case se.code == http.StatusUnauthorized || se.code == http.StatusForbidden:
			return CallResult{Content: "MCP 鉴权失败（令牌无效或无权限）", IsError: true, Kind: "auth"}
		case se.code == http.StatusTooManyRequests || se.code >= 500:
			return CallResult{Kind: "transient"}
		case se.code == http.StatusBadRequest || se.code == http.StatusNotFound:
			return CallResult{Content: se.msg, IsError: true, Kind: "business"}
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return CallResult{Kind: "transient"}
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return CallResult{Kind: "transient"}
	}
	return CallResult{Kind: "fatal"}
}

// 编译期断言：Client 实现端口。
var _ ports.MCPClient = (*Client)(nil)

// ArgsHash 与 runtime/沙箱同样算法（sha256 前 16 位），便于跨服务比对审计。
func ArgsHash(args []byte) string {
	sum := sha256.Sum256(args)
	return hex.EncodeToString(sum[:])[:16]
}

// EndpointHost 取出 host（用于审计与错误消息，不含路径与查询串）。
func EndpointHost(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return u.Host
}
