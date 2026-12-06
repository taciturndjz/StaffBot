package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
	"time"

	"staffbot/kit/objstore"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// wsBox 是可编程沙箱替身：模拟 find 输出、符号链接、文件读写。
type wsBox struct {
	files   map[string][]byte // rel -> content
	symlink map[string]bool   // rel -> 是符号链接（find 能看到但读会逃逸）
	reflect map[string]string // rel -> realpath（模拟符号链接目录）
}

func newWSBox() *wsBox {
	return &wsBox{files: map[string][]byte{}, symlink: map[string]bool{}, reflect: map[string]string{}}
}

func (b *wsBox) Ensure(context.Context, ports.WorkspaceRef) (string, error) { return "ctr", nil }
func (b *wsBox) Exec(_ context.Context, _ ports.WorkspaceRef, req ports.ExecRequest) (ports.ExecResult, error) {
	if len(req.Argv) == 0 {
		return ports.ExecResult{}, nil
	}
	// 一次 sha256sum 拿全部指纹（与真实实现同一形状："<64hex>  ./rel"）。
	if req.Argv[0] == "sh" && strings.Contains(strings.Join(req.Argv, " "), "sha256sum") {
		var sb strings.Builder
		for rel, data := range b.files {
			if domain.IsProtectedWorkspacePath(rel) {
				continue
			}
			if len(data) > domain.MaxSyncFileBytes {
				continue
			}
			sum := sha256.Sum256(data)
			sb.WriteString(hex.EncodeToString(sum[:]) + "  ./" + rel + "\n")
		}
		return ports.ExecResult{Stdout: []byte(sb.String()), ExitCode: 0}, nil
	}
	// CollectOutputs 的 find：只扫 /workspace/outputs。
	if req.Argv[0] == "find" {
		var sb strings.Builder
		for rel, data := range b.files {
			if !strings.HasPrefix(rel, "outputs/") {
				continue
			}
			sb.WriteString(strconv.Itoa(len(data)) + " /workspace/" + rel + "\n")
		}
		return ports.ExecResult{Stdout: []byte(sb.String()), ExitCode: 0}, nil
	}
	return ports.ExecResult{ExitCode: 0}, nil
}

func (b *wsBox) ReadFile(_ context.Context, _ ports.WorkspaceRef, rel string) ([]byte, error) {
	if b.symlink[rel] {
		return nil, domain.ErrNotFound
	}
	data, ok := b.files[rel]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return data, nil
}
func (b *wsBox) WriteFile(_ context.Context, _ ports.WorkspaceRef, rel string, data []byte) error {
	b.files[rel] = append([]byte{}, data...)
	return nil
}
func (b *wsBox) ResolvePath(_ context.Context, _ ports.WorkspaceRef, rel string) (string, error) {
	if to, ok := b.reflect[rel]; ok {
		return to, nil
	}
	return domain.WorkspaceRoot + "/" + rel, nil
}
func (b *wsBox) Idle(context.Context, time.Duration, int) ([]ports.WorkspaceRef, error) {
	return nil, nil
}
func (b *wsBox) Stop(context.Context, ports.WorkspaceRef) error   { return nil }
func (b *wsBox) Remove(context.Context, ports.WorkspaceRef) error { return nil }

func wsSvc(t *testing.T) (*Service, *wsBox, *objstore.Local) {
	t.Helper()
	box := newWSBox()
	local, err := objstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := New(box, nil, nil)
	svc.Objects = local
	return svc, box, local
}

// 跨租户的 object_key 必须被拒（否则就是偷读别的租户的附件）。
func TestSyncInputsRejectsCrossTenantKey(t *testing.T) {
	svc, box, local := wsSvc(t)
	ctx := context.Background()
	key := objstore.TenantKey("t2", "uploads", "u1", "a.csv")
	if _, err := local.Put(ctx, key, bytes.NewReader([]byte("x")), 1, "text/csv"); err != nil {
		t.Fatal(err)
	}
	paths, skipped, _, err := svc.SyncInputs(ctx, "t1", "w1", []WorkspaceFile{
		{ObjectKey: key, Filename: "a.csv"},
	})
	if err == nil {
		t.Fatalf("全部跳过应报错，得到 paths=%v", paths)
	}
	if len(skipped) == 0 || !strings.Contains(skipped[0], "不属于当前租户") {
		t.Fatalf("应说明跨租户拒绝: %v", skipped)
	}
	if len(box.files) != 0 {
		t.Fatalf("跨租户文件绝不能写进工作区: %v", box.files)
	}
	// 错误信息里不能回显别人的 key（不泄露存在性）。
	for _, s := range skipped {
		if strings.Contains(s, key) {
			t.Fatalf("跳过原因不应回显完整 key: %v", skipped)
		}
	}
}

// 文件名穿越：`../../x.sh` 只能落到 inputs/x.sh。
func TestSyncInputsSanitizesFilename(t *testing.T) {
	svc, box, local := wsSvc(t)
	ctx := context.Background()
	key := objstore.TenantKey("t1", "uploads", "u1", "x.sh")
	if _, err := local.Put(ctx, key, bytes.NewReader([]byte("echo hi")), 7, "text/plain"); err != nil {
		t.Fatal(err)
	}
	paths, _, _, err := svc.SyncInputs(ctx, "t1", "w1", []WorkspaceFile{
		{ObjectKey: key, Filename: "../../x.sh"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "/workspace/inputs/x.sh" {
		t.Fatalf("文件名应被清洗成 basename: %v", paths)
	}
	if _, ok := box.files["inputs/x.sh"]; !ok {
		t.Fatalf("应按安全名写入: %v", box.files)
	}
}

// 产物回收：符号链接不能把 /etc/passwd 打包出去。
func TestCollectOutputsIgnoresSymlinks(t *testing.T) {
	svc, box, _ := wsSvc(t)
	ctx := context.Background()
	box.files["outputs/real.md"] = []byte("# ok\n")
	// 符号链接：ReflectPath 指到 /etc/passwd，且 ReadFile 会失败。
	box.files["outputs/evil.md"] = []byte("root:x:0:0")
	box.reflect["outputs/evil.md"] = "/etc/passwd"

	out, skipped, err := svc.CollectOutputs(ctx, "t1", "w1", "r1")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range out {
		if f.Filename == "evil.md" {
			t.Fatalf("符号链接/越界路径绝不能进产物: %+v", out)
		}
	}
	if len(out) != 1 || out[0].Filename != "real.md" {
		t.Fatalf("只应回收真实文件: %+v", out)
	}
	if len(skipped) == 0 {
		t.Fatal("被跳过的越界文件必须如实上报（禁止静默）")
	}
}

// 产物 key 必须在租户前缀下（下载侧才能靠前缀做租户隔离）。
func TestCollectOutputsKeyHasTenantPrefix(t *testing.T) {
	svc, box, _ := wsSvc(t)
	box.files["outputs/a.txt"] = []byte("hi")
	out, _, err := svc.CollectOutputs(context.Background(), "t1", "w1", "r9")
	if err != nil || len(out) != 1 {
		t.Fatalf("应回收 1 个: %+v err=%v", out, err)
	}
	if !objstore.BelongsToTenant(out[0].ObjectKey, "t1") {
		t.Fatalf("产物 key 必须在租户前缀下: %q", out[0].ObjectKey)
	}
	if !strings.Contains(out[0].ObjectKey, "artifacts/r9/") {
		t.Fatalf("产物 key 应按 run 归档: %q", out[0].ObjectKey)
	}
}
