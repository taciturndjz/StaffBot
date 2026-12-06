package objstore

import (
	"context"
	"io"
	"strings"
	"testing"
)

// Local.List 只列指定前缀下的对象，且不能把 .meta.json 旁挂当对象吐出来。
func TestLocalListPrefix(t *testing.T) {
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, k := range []string{"tenants/t1/avatars/a.png", "tenants/t1/avatars/b.png", "tenants/t2/avatars/c.png", "probe/x.txt"} {
		if _, err := l.Put(ctx, k, strings.NewReader("x"), 1, "text/plain"); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := l.ListLimit(ctx, "tenants/t1/", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("前缀过滤不对: %+v", got)
	}
	for _, m := range got {
		if !strings.HasPrefix(m.Key, "tenants/t1/") || strings.HasSuffix(m.Key, ".meta.json") {
			t.Fatalf("列出了不该有的 key: %s", m.Key)
		}
		if m.Size != 1 || m.ContentType != "text/plain" {
			t.Fatalf("元信息没带上: %+v", m)
		}
	}
	all, _, err := l.ListLimit(ctx, "", 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("全量列取不对: n=%d err=%v", len(all), err)
	}
}

// 探针必须走完写-读-删闭环：成功返回耗时，失败说明哪一步；对象不残留。
func TestProbeRoundTrip(t *testing.T) {
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := Probe(ctx, l); err != nil {
		t.Fatalf("探针失败: %v", err)
	}
	left, _, err := l.ListLimit(ctx, "probe/", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("探针对象没删干净: %+v", left)
	}
	if _, err := Probe(ctx, nil); err == nil {
		t.Fatal("nil Store 必须报错")
	}
}

// 写不进去时探针必须失败（不是"看着跑完了"）。
func TestProbeFailsOnBrokenStore(t *testing.T) {
	if _, err := Probe(context.Background(), brokenStore{}); err == nil {
		t.Fatal("坏后端必须报错")
	}
}

type brokenStore struct{ Store }

func (brokenStore) Put(context.Context, string, io.Reader, int64, string) (Meta, error) {
	return Meta{}, ErrInvalidKey
}
