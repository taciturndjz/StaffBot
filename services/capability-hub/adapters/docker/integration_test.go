//go:build integration

// 真 Docker + 真 PG 的沙箱集成测试：验证隔离约束与 6 大工具真的能跑。
//
// 没有 Docker socket（Windows 本机 / CI 无 daemon）时**显式 Skip**，不伪装成功。
package docker_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"staffbot/services/capability-hub/adapters/docker"
	"staffbot/services/capability-hub/ports"
)

func newClient(t *testing.T) *docker.Client {
	t.Helper()
	host := os.Getenv("SB_DOCKER_HOST")
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	if _, err := os.Stat("/var/run/docker.sock"); err != nil && !strings.HasPrefix(host, "tcp://") {
		t.Skip("没有 Docker socket，跳过沙箱集成测试（在 compose 容器内或 Linux 上跑）")
	}
	image := os.Getenv("SB_SANDBOX_IMAGE")
	if image == "" {
		image = "staffbot/sandbox:dev"
	}
	return docker.New(docker.Options{Host: host, Image: image, ContainerPrefix: "sb-itest"}, nil)
}

// 核心闭环：写 → 读 → 改 → 搜 → 跑命令；同时验证「断网」与「根文件系统只读」。
func TestSandboxIsolationAndTools(t *testing.T) {
	box := newClient(t)
	ref := ports.WorkspaceRef{TenantID: "01930000-0000-7000-8000-000000000001", WorkspaceID: "itest-" + time.Now().Format("150405.000000")}
	ctx := context.Background()
	t.Cleanup(func() {
		_ = box.Remove(context.Background(), ref)
	})

	if _, err := box.Ensure(ctx, ref); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	// 写（含自动建父目录）
	if err := box.WriteFile(ctx, ref, "src/main.py", []byte("print('hi')\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	// 读
	got, err := box.ReadFile(ctx, ref, "src/main.py")
	if err != nil || string(got) != "print('hi')\n" {
		t.Fatalf("read: %q err=%v", got, err)
	}
	// 改（写回）
	if err := box.WriteFile(ctx, ref, "src/main.py", []byte("print('bye')\n")); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if got, _ := box.ReadFile(ctx, ref, "src/main.py"); string(got) != "print('bye')\n" {
		t.Fatalf("rewrite 未生效: %q", got)
	}
	// 搜（rg 在镜像里）
	res, err := box.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"rg", "--line-number", "print", "."}})
	if err != nil || res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "src/main.py") {
		t.Fatalf("grep: exit=%d out=%q err=%v", res.ExitCode, res.Stdout, err)
	}
	// 根文件系统只读 + 断网
	res, _ = box.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"sh", "-c", "echo x > /etc/probe"}})
	if res.ExitCode == 0 {
		t.Fatal("根文件系统必须只读")
	}
	res, _ = box.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"sh", "-c", "getent hosts example.com || exit 7"}})
	if res.ExitCode != 7 {
		t.Fatalf("容器必须无网络（期望解析失败）: exit=%d out=%q", res.ExitCode, res.Stdout)
	}
	// 非 root
	res, _ = box.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"id", "-u"}})
	if strings.TrimSpace(string(res.Stdout)) != "1000" {
		t.Fatalf("必须以 uid 1000 运行: %q", res.Stdout)
	}
}

// 超时必须强杀（不能让 shell.exec 挂死 run）。
func TestSandboxExecTimeoutKills(t *testing.T) {
	box := newClient(t)
	ref := ports.WorkspaceRef{TenantID: "01930000-0000-7000-8000-000000000001", WorkspaceID: "itest-timeout"}
	ctx := context.Background()
	t.Cleanup(func() { _ = box.Remove(context.Background(), ref) })
	if _, err := box.Ensure(ctx, ref); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	start := time.Now()
	res, err := box.Exec(ctx, ref, ports.ExecRequest{
		Argv: []string{"sh", "-c", "sleep 30"}, Timeout: 1500 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if !res.TimedOut && res.ExitCode == 0 {
		t.Fatalf("超时没被强杀: exit=%d", res.ExitCode)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("强杀太慢：%v", elapsed)
	}
}

// 符号链接逃逸：工作区里指向 /etc 的链接必须被识别为越界。
func TestSandboxSymlinkEscapeDetected(t *testing.T) {
	box := newClient(t)
	ref := ports.WorkspaceRef{TenantID: "01930000-0000-7000-8000-000000000001", WorkspaceID: "itest-symlink"}
	ctx := context.Background()
	t.Cleanup(func() { _ = box.Remove(context.Background(), ref) })
	if _, err := box.Ensure(ctx, ref); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	res, err := box.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"ln", "-sf", "/etc", "link"}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("创建符号链接失败: %v exit=%d", err, res.ExitCode)
	}
	real, err := box.ResolvePath(ctx, ref, "link/passwd")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if strings.HasPrefix(real, "/workspace") {
		t.Fatalf("逃逸链接必须解析到工作区外: %q", real)
	}
}
