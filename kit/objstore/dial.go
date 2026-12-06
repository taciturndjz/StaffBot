package objstore

import (
	"context"
	"fmt"
	"net"
	"time"
)

// BlockedIP 是对象存储出站的唯一地址黑名单：云元数据与链路本地。
//
// 为什么放行私网：自托管 MinIO 就在内网，拒私网等于这个功能不可用。
// 为什么单独放一个函数：app 层校验与拨号时校验必须用**同一套规则**，
// 两处各写一份迟早漂移（历史上就是这么漏的）。
func BlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, s := range []string{"100.100.100.200", "fd00:ec2::254"} {
		if ip.Equal(net.ParseIP(s)) {
			return true
		}
	}
	return false
}

// SafeDialContext 是 http.Transport 的拨号器：**解析与拨号用同一份结果**。
//
// 这是 DNS 重绑定（rebinding）的唯一正确解法：先解析 → 逐 IP 校验 → 直接拨那个 IP。
// 只在校验时解析、拨号时把域名再交给 Dialer（它自己再解析一次），
// 攻击者只要让第二次解析返回 169.254.169.254 就能穿过校验（TTL=0 即可做到）。
// TLS SNI 与 Host 头由 net/http 用原始 URL 设置，拨 IP 不影响证书校验。
//
// 规则比 MCP 的出站守卫**宽**：放行私网（内网 MinIO 是合法部署），只堵元数据/链路本地。
func SafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("objstore: 地址格式非法 %q: %w", addr, err)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("objstore: 解析 %s 失败: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("objstore: %s 没有可用地址", host)
	}
	for _, a := range ips {
		if BlockedIP(a.IP) {
			return nil, fmt.Errorf("objstore: %s 解析到链路本地/云元数据地址 %s，已拒绝", host, a.IP)
		}
	}
	// 逐 IP 试拨（第一份解析结果里可能有 IPv6 不通的情况）。
	d := &net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	for _, a := range ips {
		conn, derr := d.DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, fmt.Errorf("objstore: 连接 %s 失败: %w", host, lastErr)
}
