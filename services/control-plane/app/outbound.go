package app

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// ErrOutboundBlocked 是出站目标被拒（SSRF 守卫），对外只暴露这一句话，不泄露解析细节。
// errOutboundBlocked 是出站目标被拒（SSRF 守卫）。
var errOutboundBlocked = errors.New("该地址不允许访问（只允许公网 http/https 主机）")

// allowLoopback 是本地联调开关：SB_OUTBOUND_ALLOW_LOOPBACK=1 时才允许回环/私网地址
// （本机 ollama / 测试桩）。默认关闭 —— 成员自填地址一律按公网处理。
func allowLoopback() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SB_OUTBOUND_ALLOW_LOOPBACK"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// guardOutboundURL 是成员可控出站地址的唯一守卫（模型 base_url 等）。
//
// 检查两遍：字面量（IP/保留域名）与解析结果（防 DNS 指回内网）。
// 只拦「成员自己填的地址」；运维用 env 配的地址不走这里。
func guardOutboundURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errOutboundBlocked
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errOutboundBlocked
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || blockedHostName(host) {
		return errOutboundBlocked
	}
	if ip := net.ParseIP(host); ip != nil {
		if !reachableIP(ip) {
			return errOutboundBlocked
		}
		return nil
	}
	// 域名必须解析出至少一个公网地址，且不能有任何内网地址（否则等于给了内网跳板）。
	ips, lerr := net.LookupIP(host)
	if lerr != nil || len(ips) == 0 {
		return fmt.Errorf("域名无法解析：%s", host)
	}
	for _, ip := range ips {
		if !reachableIP(ip) {
			return errOutboundBlocked
		}
	}
	return nil
}

// reachableIP：默认只放行公网；开了 SB_OUTBOUND_ALLOW_LOOPBACK 后额外放行回环/私网，
// 但链路本地（含 169.254.169.254 云元数据）与组播始终拒绝。
func reachableIP(ip net.IP) bool {
	if allowLoopback() {
		return !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsMulticast() && !ip.IsUnspecified()
	}
	return publicIP(ip)
}

// blockedHostName 分两级：
//   - 云元数据域名**永远**拒绝（放行它等于把云上 IAM 临时凭据交出去）；
//   - 本地/内网保留域名受 SB_OUTBOUND_ALLOW_LOOPBACK 控制 —— 本机 ollama 与
//     docker 的 host.docker.internal 都在这条路上，不放开就永远接不进本地模型/本地网关。
func blockedHostName(host string) bool {
	for _, bad := range []string{"metadata", "metadata.google.internal"} {
		if host == bad {
			return true
		}
	}
	if allowLoopback() {
		return false
	}
	if host == "localhost" {
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan", ".home", ".intranet"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// publicIP 判定公网单播地址：loopback / 私网 / 链路本地（含 169.254.169.254 元数据）/
// CGNAT 100.64/10 / 未指定 / 组播 / 广播 一律拒绝。
func publicIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // CGNAT 100.64/10
			return false
		case v4[0] == 0, v4[0] == 255:
			return false
		}
		return true
	}
	// IPv6：只放行全球单播（2000::/3）。
	return len(ip) == net.IPv6len && ip[0]&0xe0 == 0x20
}
