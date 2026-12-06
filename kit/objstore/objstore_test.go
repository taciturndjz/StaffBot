package objstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func newLocal(t *testing.T) *Local {
	t.Helper()
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// 路径穿越是本地后端的第一道门：key 拼进文件路径前必须被挡住。
func TestObjstoreRejectsPathEscape(t *testing.T) {
	l := newLocal(t)
	bad := []string{
		"", "/etc/passwd", "a/../../etc/passwd", "../x", "a//b", "a/./b",
		"a\\b", "a\x00b", "a\nb",
	}
	for _, k := range bad {
		if err := ValidateKey(k); err == nil {
			t.Fatalf("%q 必须被拒绝", k)
		}
		if _, err := l.Put(context.Background(), k, strings.NewReader("x"), 1, "text/plain"); err == nil {
			t.Fatalf("%q 写入必须失败", k)
		}
	}
	// 合法 key
	for _, k := range []string{"a.txt", "tenants/t1/uploads/u1/a.csv", "x/y/z.bin"} {
		if err := ValidateKey(k); err != nil {
			t.Fatalf("%q 应合法: %v", k, err)
		}
	}
}

func TestPutGetDeleteRoundTrip(t *testing.T) {
	l := newLocal(t)
	ctx := context.Background()
	key := TenantKey("t1", "uploads", "u1", "data.csv")
	body := []byte("a,b\n1,2\n")
	m, err := l.Put(ctx, key, bytes.NewReader(body), int64(len(body)), "text/csv")
	if err != nil {
		t.Fatal(err)
	}
	if m.Size != int64(len(body)) || m.SHA256 == "" || m.ContentType != "text/csv" {
		t.Fatalf("元信息不对: %+v", m)
	}
	if !BelongsToTenant(key, "t1") || BelongsToTenant(key, "t2") {
		t.Fatalf("租户前缀判定错误: %q", key)
	}

	rc, meta, err := l.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, body) || meta.SHA256 != m.SHA256 {
		t.Fatalf("读回内容不一致: %q meta=%+v", got, meta)
	}

	// 覆写要原子可见（读到的要么旧要么新，不能是半个）。
	body2 := []byte(strings.Repeat("x", 4096))
	if _, err := l.Put(ctx, key, bytes.NewReader(body2), int64(len(body2)), "text/csv"); err != nil {
		t.Fatal(err)
	}
	rc2, _, _ := l.Get(ctx, key)
	got2, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if !bytes.Equal(got2, body2) {
		t.Fatalf("覆写未生效: len=%d", len(got2))
	}

	if err := l.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Get(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应 ErrNotFound，得到 %v", err)
	}
	// 幂等删除
	if err := l.Delete(ctx, key); err != nil {
		t.Fatalf("重复删除不应报错: %v", err)
	}
}

func TestPutRejectsOversizeAndSizeMismatch(t *testing.T) {
	l := newLocal(t)
	ctx := context.Background()
	// 超过上限：必须拒绝（不能靠调用方自觉）。
	big := bytes.NewReader(make([]byte, MaxObjectBytes+1))
	if _, err := l.Put(ctx, "big.bin", big, -1, "application/octet-stream"); err == nil {
		t.Fatal("超过上限必须拒绝")
	}
	// 声明大小与实际不一致：拒绝（防「声明 1MB 实际 100MB」）。
	if _, err := l.Put(ctx, "m.bin", strings.NewReader("abc"), 99, ""); err == nil {
		t.Fatal("大小不一致必须拒绝")
	}
}

// 后端选择：配了 s3 却静默用本地 = 假成功，必须启动即报错。
func TestOpenStoreBackendSelection(t *testing.T) {
	if _, err := OpenStore(Options{Backend: "s3", Dir: t.TempDir()}); err == nil {
		t.Fatal("s3 缺 endpoint/bucket/凭据时必须报错（不能回落到本地）")
	}
	if _, err := OpenStore(Options{Backend: "local"}); err == nil {
		t.Fatal("local 后端缺目录必须报错")
	}
	l, err := OpenStore(Options{Dir: t.TempDir()})
	if err != nil || l == nil {
		t.Fatalf("默认应为 local: %v", err)
	}
	if _, err := OpenStore(Options{Backend: "cos"}); err == nil {
		t.Fatal("未知 backend 必须报错")
	}
}
