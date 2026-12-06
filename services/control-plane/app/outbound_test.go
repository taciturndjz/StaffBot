package app

import (
	"errors"
	"testing"

	"staffbot/services/control-plane/domain"
)

// SSRF 守卫必须挡住内网/元数据/非 http(s)，且默认不放行回环。
// 只测字面量与保留域名（不依赖 DNS），解析路径由「域名解析失败即拒」兜住。
func TestGuardOutboundURL(t *testing.T) {
	blocked := []string{
		"http://169.254.169.254/latest/meta-data/", // 云元数据
		"http://127.0.0.1:11434/v1",                // 回环
		"http://10.0.0.5/v1",                       // 私网
		"http://192.168.1.10/v1",
		"http://100.64.0.1/v1",     // CGNAT
		"http://localhost:8080/v1", // 保留名
		"http://metadata.google.internal/",
		"ftp://example.com/", // 非 http(s)
		"file:///etc/passwd",
		"http://[::1]/v1", // IPv6 回环
		"http://0.0.0.0:8080/",
		"not-a-url",
		"",
	}
	for _, raw := range blocked {
		if err := guardOutboundURL(raw); err == nil {
			t.Fatalf("%q 必须被 SSRF 守卫拒绝", raw)
		}
	}

	// 公网字面量直接放行（不查 DNS）。
	if err := guardOutboundURL("https://1.1.1.1/v1"); err != nil {
		t.Fatalf("公网地址应放行: %v", err)
	}

	// 本地联调开关只放开回环/私网，元数据地址仍然拒绝。
	t.Setenv("SB_OUTBOUND_ALLOW_LOOPBACK", "1")
	if err := guardOutboundURL("http://127.0.0.1:11434/v1"); err != nil {
		t.Fatalf("开了回环开关后本机地址应放行: %v", err)
	}
	if err := guardOutboundURL("http://169.254.169.254/"); err == nil {
		t.Fatal("云元数据地址在任何开关下都必须拒绝")
	}
}

// blockedHostName 两级判定：本地保留域名受开关控制（host.docker.internal 是容器访问
// 宿主的唯一地址，关着就接不进本机模型/网关），云元数据域名永远拒绝。
// 只测 hostname 判定本身，不依赖 DNS。
func TestBlockedHostName(t *testing.T) {
	for _, h := range []string{"localhost", "host.docker.internal", "gw.corp.internal", "x.local", "y.lan"} {
		if !blockedHostName(h) {
			t.Fatalf("默认必须拒绝 %s", h)
		}
	}
	t.Setenv("SB_OUTBOUND_ALLOW_LOOPBACK", "1")
	for _, h := range []string{"localhost", "host.docker.internal", "gw.corp.internal"} {
		if blockedHostName(h) {
			t.Fatalf("开了回环开关后 %s 应放行", h)
		}
	}
	for _, h := range []string{"metadata", "metadata.google.internal"} {
		if !blockedHostName(h) {
			t.Fatalf("%s 在任何开关下都必须拒绝", h)
		}
	}
}

// ACL 白名单：未知 subject/effect/权限键一律拒绝（否则「批准共享」可能变成锁人）。
func TestValidateACL(t *testing.T) {
	ok := []domain.ACLEntry{
		{SubjectType: "user", SubjectID: "user:01930000-0000-7000-8000-000000000013", Effect: "allow", Permissions: []string{domain.PermEmployeeUse}},
		{SubjectType: "dept", SubjectID: "dept:PLATFORM", Effect: "allow", Permissions: []string{domain.PermEmployeeUse}},
	}
	if err := domain.ValidateACL(ok); err != nil {
		t.Fatalf("合法条目被拒: %v", err)
	}
	bad := [][]domain.ACLEntry{
		{{SubjectType: "group", SubjectID: "g1", Effect: "allow"}},
		{{SubjectType: "user", SubjectID: "u1", Effect: "grant"}},
		{{SubjectType: "user", SubjectID: "", Effect: "allow"}},
		{{SubjectType: "user", SubjectID: "u1", Effect: "allow", Permissions: []string{"evil.key"}}},
	}
	for i, entries := range bad {
		if err := domain.ValidateACL(entries); !errors.Is(err, domain.ErrACLInvalid) {
			t.Fatalf("第 %d 组非法条目必须被拒: %v", i, err)
		}
	}
}
