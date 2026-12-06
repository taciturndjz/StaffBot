//go:build integration

// 真 Docker 的 app 层集成测试：工具链（写→读→改→搜→跑命令）+ 大输出落盘。
package app_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"staffbot/services/capability-hub/adapters/docker"
	"staffbot/services/capability-hub/app"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

func newSvc(t *testing.T) (*app.Service, string) {
	t.Helper()
	if _, err := os.Stat("/var/run/docker.sock"); err != nil {
		t.Skip("没有 Docker socket，跳过沙箱集成测试")
	}
	image := os.Getenv("SB_SANDBOX_IMAGE")
	if image == "" {
		image = "staffbot/sandbox:dev"
	}
	box := docker.New(docker.Options{Host: "unix:///var/run/docker.sock", Image: image, ContainerPrefix: "sb-iapp"}, nil)
	ws := "iapp-" + time.Now().Format("150405.000000")
	t.Cleanup(func() {
		_ = box.Remove(context.Background(), portsRef(ws))
	})
	return app.New(box, nil, nil), ws
}

func portsRef(ws string) ports.WorkspaceRef {
	return ports.WorkspaceRef{TenantID: "t1", WorkspaceID: ws}
}

func TestToolChainAgainstRealSandbox(t *testing.T) {
	svc, ws := newSvc(t)
	ctx := context.Background()
	call := func(tool string, args string) app.CallResult {
		return svc.Call(ctx, app.CallRequest{
			TenantID: "t1", RunID: "r1", CallID: "c1", WorkspaceID: ws, Tool: tool, Args: []byte(args),
		})
	}

	if res := call("fs.write", `{"path":"src/a.txt","content":"hello world\nsecond line\n"}`); res.IsError {
		t.Fatalf("fs.write: %s (%s)", res.Content, res.ErrorKind)
	}
	res := call("fs.read", `{"path":"src/a.txt"}`)
	if res.IsError {
		t.Fatalf("fs.read: %s (%s)", res.Content, res.ErrorKind)
	}
	if !strings.Contains(string(res.Content), "1\thello world") {
		t.Fatalf("fs.read 行号输出错误: %q", res.Content)
	}
	if res := call("fs.edit", `{"path":"src/a.txt","old_string":"hello world","new_string":"hello sandbox"}`); res.IsError {
		t.Fatalf("fs.edit: %s (%s)", res.Content, res.ErrorKind)
	}
	// 零命中必须是 business（模型可自愈），不是 fatal。
	if res := call("fs.edit", `{"path":"src/a.txt","old_string":"nope-nope","new_string":"x"}`); !res.IsError || res.ErrorKind != domain.ErrBusiness {
		t.Fatalf("零命中应 business: %+v", res)
	}
	if res := call("fs.grep", `{"pattern":"sandbox"}`); res.IsError || !strings.Contains(string(res.Content), "src/a.txt") {
		t.Fatalf("fs.grep: %s (%s)", res.Content, res.ErrorKind)
	}
	if res := call("fs.glob", `{"pattern":"*.txt"}`); res.IsError || !strings.Contains(string(res.Content), "src/a.txt") {
		t.Fatalf("fs.glob: %s (%s)", res.Content, res.ErrorKind)
	}
	if res := call("shell.exec", `{"command":"cat src/a.txt | head -1"}`); res.IsError ||
		!strings.Contains(string(res.Content), "hello sandbox") {
		t.Fatalf("shell.exec: %s (%s)", res.Content, res.ErrorKind)
	}
	// 大输出必须落盘并给出引用（上下文只留预览）。
	big := strings.Repeat("y", 300)
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString(big + "\n")
	}
	writeArg := strings.ReplaceAll(strings.ReplaceAll(`{"path":"big.txt","content":"BIG"}`, "BIG", b.String()), "\n", `\n`)
	if res := call("fs.write", writeArg); res.IsError {
		t.Fatalf("写大文件: %s", res.Content)
	}
	res = call("fs.read", `{"path":"big.txt","limit":2000}`)
	if len(res.Content) > domain.SpillThreshold {
		t.Fatalf("超 16KB 的读取结果必须落盘: %d 字节", len(res.Content))
	}
	if res.ArtifactRef == "" || !strings.Contains(string(res.Content), res.ArtifactRef) {
		t.Fatalf("必须给出 artifact 引用: %+v", res)
	}
}
