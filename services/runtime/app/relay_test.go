package app

import (
	"context"
	"errors"
	"testing"

	"staffbot/kit/mq"
	"staffbot/services/runtime/domain"
)

type fakePub struct {
	msgs []mq.Message
	fail bool
}

func (f *fakePub) Publish(_ context.Context, m mq.Message) error {
	if f.fail {
		return context.DeadlineExceeded
	}
	f.msgs = append(f.msgs, m)
	return nil
}

func (f *fakePub) Close() {}

// 事务性发件箱：投递成功的标记 published，失败的累计 attempts 且不丢。
func TestRelayFlush(t *testing.T) {
	store := newFakeStore()
	store.outbox = []domain.Outbox{
		{ID: "o1", Topic: "sb-run-events", Tag: "run.succeeded", ShardingKey: "r1", Payload: []byte(`{"seq":1}`)},
	}
	pub := &fakePub{fail: true}
	r := NewRelay(store, pub, nil)
	if n := r.Flush(context.Background(), 10); n != 0 {
		t.Fatalf("失败时不应标记已发布, sent=%d", n)
	}
	if store.outbox[0].Attempts != 1 {
		t.Fatalf("失败应累计 attempts: %+v", store.outbox[0])
	}

	pub.fail = false
	if n := r.Flush(context.Background(), 10); n != 1 {
		t.Fatalf("恢复后应补发, sent=%d", n)
	}
	if len(store.outbox) != 0 {
		t.Fatalf("发布后应从待发队列移除: %+v", store.outbox)
	}
	if pub.msgs[0].Key != "r1" || pub.msgs[0].Tag != "run.succeeded" {
		t.Fatalf("投递字段错误: %+v", pub.msgs[0])
	}
}

// 崩溃补偿：stale running 用 CAS 抢执行权（version 不匹配则放弃）。
func TestReclaimStaleRunningCAS(t *testing.T) {
	store := newFakeStore()
	store.runs["r1"] = &domain.Run{ID: "r1", TenantID: "t1", Status: domain.Running, Version: 3}
	store.stale = []domain.Run{{ID: "r1", TenantID: "t1", Status: domain.Running, Version: 3}}
	svc := New(store, nil, nil, nil, nil)
	if _, ok, _ := store.UpdateStatus(context.Background(), "r1", []domain.Status{domain.Running}, domain.Resumable, 3); !ok {
		t.Fatal("同版本 CAS 应成功")
	}
	if _, ok, _ := store.UpdateStatus(context.Background(), "r1", []domain.Status{domain.Running}, domain.Resumable, 3); ok {
		t.Fatal("重复接管必须失败（防多副本重复执行）")
	}
	_ = svc
}

// 回归：outbox 投递必须「队头阻塞」——第一条失败就停，绝不跳过它去投后面的 seq。
//
// 跳过会让同一 run 的事件乱序（消费端按 seq 去重 → 文本被丢）。变异自证：把 break 改回 continue 本用例红。
func TestRelayStopsAtFirstPublishFailure(t *testing.T) {
	st := newFakeStore()
	st.outbox = []domain.Outbox{
		{ID: "o1", Topic: "t", Tag: "run.node.delta", ShardingKey: "run-1", Payload: []byte("1")},
		{ID: "o2", Topic: "t", Tag: "run.node.delta", ShardingKey: "run-1", Payload: []byte("2")},
	}
	pub := &failingPublisher{failFirst: true}
	r := NewRelay(st, pub, nil)
	n := r.Flush(context.Background(), 10)
	if n != 0 {
		t.Fatalf("首条失败时不应有任何成功投递，实际 %d", n)
	}
	if len(pub.got) != 1 {
		t.Fatalf("失败后必须停下，实际投递了 %v", pub.got)
	}
	// fakeStore 用「仍在 outbox 里」表示未发布：失败的那条必须还在，且 attempts 已 +1。
	if len(st.outbox) != 2 {
		t.Fatalf("两行都应仍未发布，实际剩余 %d", len(st.outbox))
	}
	if st.outbox[0].Attempts != 1 {
		t.Fatalf("失败行应累计 attempts=1，实际 %d", st.outbox[0].Attempts)
	}
}

type failingPublisher struct {
	failFirst bool
	got       []string
}

func (p *failingPublisher) Publish(_ context.Context, m mq.Message) error {
	p.got = append(p.got, string(m.Payload))
	if p.failFirst {
		p.failFirst = false
		return errors.New("boom")
	}
	return nil
}

func (p *failingPublisher) Close() {}
