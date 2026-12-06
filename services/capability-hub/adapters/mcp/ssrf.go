package mcp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"staffbot/services/capability-hub/ports"
)

// Guard 是 SSRF 出站守卫：先解析 DNS（或直接解析 IP 字面量），再**逐 IP** 校验，
// 只有全部通过才拨号。仅校验 hostname 的写法挡不住 `evil.com → 127.0.0.1` 这类 DNS 重绑定。
type Guard struct {
	// Allow 是显式放行清单（host 或 CIDR）：内网联调/集成测试用，默认空 = 严禁私网。
	Allow []string
	// Dial 供测试注入（默认 net.Dialer）。
	Dial *net.Dialer
	// Resolver 供测试注入（默认 net.DefaultResolver）。
	Resolver Resolver
	// dialFn 仅供单测替换「真拨号」（生产走 Dial.DialContext）。
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Resolver 是 DNS 解析端口（*net.Resolver 满足它；测试可注入固定答案）。
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// NewGuardFromEnv 按 SB_MCP_ALLOWLIST（逗号分隔 host/CIDR）建守卫。
func NewGuardFromEnv() *Guard {
	g := &Guard{Dial: &net.Dialer{Timeout: 10 * time.Second}, Resolver: net.DefaultResolver}
	for _, item := range strings.Split(os.Getenv("SB_MCP_ALLOWLIST"), ",") {
		if v := strings.TrimSpace(item); v != "" {
			g.Allow = append(g.Allow, v)
		}
	}
	return g
}

// DialContext 是 http.Transport 的拨号器：**校验与拨号用同一份解析结果**。
//
// 这是 DNS 重绑定（rebinding）的唯一正确解法：先解析 → 逐 IP 校验 → 直接拨那个 IP。
// 若校验时解析一次、拨号时把域名再交给 Dialer（它自己再解析一次），攻击者只要让第二次
// 解析返回 127.0.0.1 就能穿过守卫（TTL=0 或轮询 A 记录都能做到）。
// TLS SNI 与 Host 头由 net/http 用原始 URL 设置，拨 IP 不影响证书校验。
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: 地址格式非法 %q", ports.ErrOutboundBlocked, addr)
	}
	ips, err := g.resolveAndCheck(ctx, host)
	if err != nil {
		return nil, err
	}
	dialFn := g.dialFn
	if dialFn == nil {
		d := g.Dial
		if d == nil {
			d = &net.Dialer{Timeout: 10 * time.Second}
		}
		dialFn = d.DialContext
	}
	// 逐个尝试已校验的 IP（IPv6 不通就退 IPv4），但绝不再解析域名。
	var lastErr error
	for _, ip := range ips {
		conn, derr := dialFn(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w: %s 无可拨地址", ports.ErrOutboundBlocked, host)
	}
	return nil, lastErr
}

// resolveAndCheck 解析 host 并逐 IP 校验；返回的 IP 就是「允许拨号」的唯一集合。
func (g *Guard) resolveAndCheck(ctx context.Context, host string) ([]netip.Addr, error) {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" {
		return nil, fmt.Errorf("%w: 空主机", ports.ErrOutboundBlocked)
	}
	// IP 字面量：直接校验，不经 resolver（白名单优先：内网联调/测试桩）。
	if addr, err := netip.ParseAddr(host); err == nil {
		if !g.allowedHost(host) {
			if err := g.checkAddr(addr); err != nil {
				return nil, err
			}
		}
		return []netip.Addr{addr}, nil
	}
	resolver := g.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		// 解析不出来不是 SSRF，但也绝不能当成允许。
		return nil, fmt.Errorf("%w: 无法解析 %s", ports.ErrOutboundBlocked, host)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: %s 无解析结果", ports.ErrOutboundBlocked, host)
	}
	// 白名单主机整机放行（内网联调/测试桩），但返回的仍是解析结果，供拨号固定使用。
	if g.allowedHost(host) {
		return ips, nil
	}
	for _, ip := range ips {
		if err := g.checkAddr(ip); err != nil {
			return nil, err
		}
	}
	return ips, nil
}

// Check 校验一个 host（域名或 IP 字面量）是否允许出站。
// 只做策略判断，不返回解析结果；真正拨号请走 DialContext（它固定用同一份解析结果）。
func (g *Guard) Check(ctx context.Context, host string) error {
	_, err := g.resolveAndCheck(ctx, host)
	return err
}

// checkAddr 拒绝回环 / 私网 / 链路本地 / 云元数据 / 未指定 / 组播。
func (g *Guard) checkAddr(ip netip.Addr) error {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("%w: %s 属于内网/回环/保留地址", ports.ErrOutboundBlocked, ip)
	}
	// 云元数据（169.254.169.254 已被 LinkLocal 覆盖，这里兜住 100.64/10 等 CGNAT 段）。
	if ip.Is4() {
		b := ip.As4()
		switch {
		case b[0] == 169 && b[1] == 254:
			return fmt.Errorf("%w: %s 是链路本地/云元数据地址", ports.ErrOutboundBlocked, ip)
		case b[0] == 100 && b[1] >= 64 && b[1] <= 127:
			return fmt.Errorf("%w: %s 属于运营商级 NAT 保留段", ports.ErrOutboundBlocked, ip)
		}
	}
	return nil
}

func (g *Guard) allowedHost(host string) bool {
	for _, item := range g.Allow {
		item = strings.ToLower(strings.TrimSpace(item))
		if item == "" {
			continue
		}
		if item == host {
			return true
		}
		if strings.Contains(item, "/") {
			if prefix, err := netip.ParsePrefix(item); err == nil {
				if addr, err := netip.ParseAddr(host); err == nil && prefix.Contains(addr.Unmap()) {
					return true
				}
			}
		}
	}
	return false
}

// AllowPlainHTTP 判断 host 是否被显式放行（内网联调/测试桩）。
// 容忍传入 host:port：放行清单写的是主机，比对时先剥端口。
func (g *Guard) AllowPlainHTTP(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return g.allowedHost(host)
}

// 编译期断言：Guard 实现出站策略端口。
var _ ports.OutboundPolicy = (*Guard)(nil)

// NewHTTPClient 返回带守卫的 http.Client（供 app 层做「测试连通」这类一次性请求）。
func (g *Guard) NewHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		DialContext:           g.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
