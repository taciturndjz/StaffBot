package mcp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"staffbot/services/capability-hub/ports"
)

// SSRF：回环 / 私网 / 链路本地 / 云元数据 / 未指定地址一律拒绝（默认 allowlist 为空）。
func TestSSRFBlocksPrivateAndMetadataIPs(t *testing.T) {
	g := &Guard{}
	blocked := []string{
		"127.0.0.1", "127.1.2.3", "::1",
		"10.0.0.1", "172.16.0.5", "172.31.255.1", "192.168.1.1",
		"169.254.169.254", "fe80::1", "fc00::1", "0.0.0.0", "100.64.0.1",
	}
	for _, ip := range blocked {
		if err := g.Check(context.Background(), ip); err == nil {
			t.Fatalf("%s 必须被拒绝", ip)
		} else if !strings.Contains(err.Error(), ErrBlocked.Error()) {
			t.Fatalf("%s 应报 ErrBlocked，得到 %v", ip, err)
		}
	}
	// 公网 IP 放行（不真的拨号，只校验策略）。
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if err := g.Check(context.Background(), ip); err != nil {
			t.Fatalf("%s 应放行: %v", ip, err)
		}
	}
	// 域名解析到私网同样拒绝（DNS 重绑定）。
	if err := g.Check(context.Background(), "localhost"); err == nil {
		t.Fatal("localhost 必须被拒绝（解析后是回环）")
	}
}

// allowlist 是唯一的例外通道：只放行显式列出的 host/CIDR。
func TestSSRFAllowlistOnlyExplicitEntries(t *testing.T) {
	g := &Guard{Allow: []string{"127.0.0.1", "10.9.0.0/16"}}
	if err := g.Check(context.Background(), "127.0.0.1"); err != nil {
		t.Fatalf("白名单内应放行: %v", err)
	}
	if err := g.Check(context.Background(), "10.9.1.2"); err != nil {
		t.Fatalf("白名单 CIDR 内应放行: %v", err)
	}
	if err := g.Check(context.Background(), "10.8.1.2"); err == nil {
		t.Fatal("CIDR 外的私网仍必须拒绝")
	}
	if err := g.Check(context.Background(), "169.254.169.254"); err == nil {
		t.Fatal("云元数据即使有别的白名单也必须拒绝")
	}
}

// 未指定/组播等边缘地址也不能漏（IsUnspecified/IsMulticast 分支）。
func TestSSRFAddrClassification(t *testing.T) {
	g := &Guard{}
	for _, raw := range []string{"224.0.0.1", "ff02::1", "::ffff:127.0.0.1"} {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			t.Fatalf("解析 %s: %v", raw, err)
		}
		if err := g.checkAddr(addr); err == nil {
			t.Fatalf("%s 必须被拒绝", raw)
		}
	}
}

// 错误分类：SSRF 拒绝不是网络抖动（auth，不重试）；超时/5xx 才是 transient。
// Classify 返回 ports.MCPError：app 只认 Kind/Msg。
func TestClassifyKinds(t *testing.T) {
	kind := func(err error) string {
		var me *ports.MCPError
		if !errors.As(Classify(err), &me) {
			return "<not-mcp-error>"
		}
		return me.Kind
	}
	if got := kind(ErrBlocked); got != "auth" {
		t.Fatalf("SSRF 拒绝应 auth（不重试），得到 %s", got)
	}
	if got := kind(&statusError{code: 429, msg: "slow"}); got != "transient" {
		t.Fatalf("429 应 transient: %s", got)
	}
	if got := kind(&statusError{code: 401, msg: "nope"}); got != "auth" {
		t.Fatalf("401 应 auth: %s", got)
	}
	if got := kind(&statusError{code: 400, msg: "bad"}); got != "business" {
		t.Fatalf("400 应 business: %s", got)
	}
	if got := kind(context.DeadlineExceeded); got != "transient" {
		t.Fatalf("超时应 transient: %s", got)
	}
}

// SSE 与 JSON 两种响应都能解析出 JSON-RPC 结果。
func TestPickJSONPayloadHandlesSSEAndJSON(t *testing.T) {
	jsonBody := []byte(`{"jsonrpc":"2.0","id":2,"result":{"ok":true}}`)
	if got := pickJSONPayload("application/json", jsonBody); string(got) != string(jsonBody) {
		t.Fatalf("JSON 响应应原样返回: %s", got)
	}
	sse := []byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"a\":1}}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"b\":2}}\n")
	got := pickJSONPayload("text/event-stream", sse)
	if !strings.Contains(string(got), `"b":2`) {
		t.Fatalf("SSE 应取最后一条 data: %s", got)
	}
	// 错标：内容是 SSE 但 content-type 写了 json —— 也要能兜住。
	if got := pickJSONPayload("application/json", sse); !strings.Contains(string(got), `"b":2`) {
		t.Fatalf("错标 content-type 也应解析 SSE: %s", got)
	}
}

// DNS 重绑定：校验时解析到公网、拨号时再解析到 127.0.0.1 —— 守卫必须固定用**校验过的那份**结果。
func TestSSRFDialPinsResolvedIP(t *testing.T) {
	// 第一次 LookupNetIP 返回公网，之后一律返回回环（模拟 TTL=0 重绑定）。
	seq := &seqResolver{answers: [][]netip.Addr{
		{netip.MustParseAddr("8.8.8.8")},   // 校验时
		{netip.MustParseAddr("127.0.0.1")}, // 若拨号再解析一次，就会拿到这个
	}}
	g := &Guard{Resolver: seq, Dial: &net.Dialer{Timeout: time.Second}}
	var dialed []string
	g.dialFn = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return nil, errors.New("stop-after-capture")
	}
	_, _ = g.DialContext(context.Background(), "tcp", "evil.example.com:443")
	calls := seq.calls
	if calls != 1 {
		t.Fatalf("只允许解析一次（校验与拨号共用结果），实际 %d 次", calls)
	}
	if len(dialed) != 1 || !strings.HasPrefix(dialed[0], "8.8.8.8:") {
		t.Fatalf("拨号目标必须是校验过的 IP，实际 %v", dialed)
	}
}

// seqResolver 按顺序返回预置答案（用完重复最后一个）。
type seqResolver struct {
	answers [][]netip.Addr
	calls   int
}

func (s *seqResolver) LookupNetIP(_ context.Context, _, _ string) ([]netip.Addr, error) {
	idx := s.calls
	s.calls++
	if idx >= len(s.answers) {
		idx = len(s.answers) - 1
	}
	return s.answers[idx], nil
}

// 目录缓存：改 server 名/endpoint/鉴权后必须失效（配置改了「60s 内没生效」极难排查）。
func TestToolCacheInvalidatedByConfigChange(t *testing.T) {
	c := New(&Guard{})
	base := Server{Name: "demo", Endpoint: "https://a.example.com", AuthMode: "none"}
	if cacheKey(base) == cacheKey(Server{Name: "demo", Endpoint: "https://b.example.com", AuthMode: "none"}) {
		t.Fatal("endpoint 变化必须换 key")
	}
	if cacheKey(base) == cacheKey(Server{Name: "demo", Endpoint: base.Endpoint, AuthMode: "bearer"}) {
		t.Fatal("鉴权方式变化必须换 key")
	}
	// 手工塞一条缓存，Invalidate 按 server 前缀清空。
	c.cache[cacheKey(base)] = toolCache{at: time.Now()}
	c.cache["other|x|none"] = toolCache{at: time.Now()}
	c.Invalidate("demo")
	if _, ok := c.cache[cacheKey(base)]; ok {
		t.Fatal("Invalidate 必须清掉该 server 的缓存")
	}
	if _, ok := c.cache["other|x|none"]; !ok {
		t.Fatal("Invalidate 不得误清别的 server")
	}
}
