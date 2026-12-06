package objstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"time"
)

// ProbePayload 是连通性探针的固定内容（1KB，足以验证读写与校验一致性）。
var ProbePayload = bytes.Repeat([]byte("staffbot-probe\n"), 64)

// Probe 用一个 1KB 对象做完整闭环：Put → Stat → Get（比对字节）→ Delete。
//
// 为什么不用 Head bucket：很多兼容实现不支持，且验证不了「真的能写」。
// 探针对象写在 probe/ 前缀下（与 tenants/ 分开），方便给桶配 1 天生命周期。
// 删除用 WithoutCancel：请求 ctx 被取消时也要尽力清掉残留。
func Probe(ctx context.Context, s Store) (time.Duration, error) {
	if s == nil {
		return 0, fmt.Errorf("objstore: probe 需要已配置的 Store")
	}
	key := fmt.Sprintf("probe/%d.txt", time.Now().UnixNano())
	start := time.Now()
	if _, err := s.Put(ctx, key, bytes.NewReader(ProbePayload), int64(len(ProbePayload)), "text/plain"); err != nil {
		return time.Since(start), fmt.Errorf("写入失败：%w", err)
	}
	defer func() { _ = s.Delete(context.WithoutCancel(ctx), key) }()
	if _, err := s.Stat(ctx, key); err != nil {
		return time.Since(start), fmt.Errorf("HEAD 失败：%w", err)
	}
	rc, _, err := s.Get(ctx, key)
	if err != nil {
		return time.Since(start), fmt.Errorf("读取失败：%w", err)
	}
	got, err := io.ReadAll(io.LimitReader(rc, int64(len(ProbePayload))+1))
	_ = rc.Close()
	if err != nil {
		return time.Since(start), fmt.Errorf("读取失败：%w", err)
	}
	if !bytes.Equal(got, ProbePayload) {
		return time.Since(start), fmt.Errorf("读回的字节与写入不一致（%d/%d 字节）", len(got), len(ProbePayload))
	}
	return time.Since(start), nil
}
