package mq

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// 这些是「真 Redis」用例：没有 Redis 就跳过（离线单测不该依赖容器）。
// 覆盖：顺序消费、失败消息不越序、超过重试上限进 DLQ。
//
// 地址优先级：SB_TEST_REDIS_ADDR > SB_REDIS_ADDR > 127.0.0.1:6379。
// 只看 6379 会让「容器把 Redis 映射到 16379」的机器永远静默 SKIP —— 门禁假绿。
func testAddr() string {
	for _, k := range []string{"SB_TEST_REDIS_ADDR", "SB_REDIS_ADDR"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return "127.0.0.1:6379"
}

func testClient(t *testing.T) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: testAddr()})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("redis 不可达（%s），跳过真 Redis 用例", testAddr())
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func TestRedisStreams_OrderedAndAck(t *testing.T) {
	rdb := testClient(t)
	topic := "sb-test-order-" + time.Now().Format("150405.000000")
	t.Cleanup(func() { rdb.Del(context.Background(), topic, topic+":dlq") })

	pub, err := NewRedis(Config{Addr: testAddr(), Group: "g", Retry: 3})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	for _, tag := range []string{"a", "b", "c"} {
		if err := pub.Publish(context.Background(), Message{Topic: topic, Tag: tag, Key: "r1", Payload: []byte(tag)}); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var got []string
	cons, err := NewConsumer(Config{Addr: testAddr(), Group: "g", Retry: 3},
		[]Subscription{{Topic: topic}}, func(_ context.Context, m Message) error {
			mu.Lock()
			got = append(got, m.Tag)
			mu.Unlock()
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	cons.block = 100 * time.Millisecond
	if err := cons.Start(); err != nil {
		t.Fatal(err)
	}
	defer cons.Shutdown()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("顺序消费失败: %v", got)
	}
	// 消费成功后 PEL 必须清空（否则会被 XAUTOCLAIM 反复重投）。
	pending, err := rdb.XPending(context.Background(), topic, "g").Result()
	if err != nil {
		t.Fatal(err)
	}
	if pending.Count != 0 {
		t.Fatalf("PEL 未清空: %+v", pending)
	}
}

func TestRedisStreams_FailedMessagesGoToDLQ(t *testing.T) {
	rdb := testClient(t)
	topic := "sb-test-dlq-" + time.Now().Format("150405.000000")
	t.Cleanup(func() { rdb.Del(context.Background(), topic, topic+":dlq") })

	pub, err := NewRedis(Config{Addr: testAddr(), Group: "g", Retry: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if err := pub.Publish(context.Background(), Message{Topic: topic, Tag: "boom", Payload: []byte("x")}); err != nil {
		t.Fatal(err)
	}

	cons, err := NewConsumer(Config{Addr: testAddr(), Group: "g", Retry: 1},
		[]Subscription{{Topic: topic}}, func(context.Context, Message) error {
			return context.DeadlineExceeded // 永远失败
		})
	if err != nil {
		t.Fatal(err)
	}
	cons.block = 50 * time.Millisecond
	cons.claim = 10 * time.Millisecond
	cons.poll = 20 * time.Millisecond
	cons.retryBackoff = time.Millisecond // 测试里别真等 100ms 起步的退避
	if err := cons.Start(); err != nil {
		t.Fatal(err)
	}
	defer cons.Shutdown()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n, _ := rdb.XLen(context.Background(), topic+":dlq").Result()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	n, _ := rdb.XLen(context.Background(), topic+":dlq").Result()
	if n == 0 {
		t.Fatal("超过重试上限的消息没有进入 DLQ")
	}
	pending, _ := rdb.XPending(context.Background(), topic, "g").Result()
	if pending != nil && pending.Count != 0 {
		t.Fatalf("DLQ 后原消息仍留在 PEL: %+v", pending)
	}
}

// 回归：一条消息失败后，同一 topic 的后续消息**不得**越过它先被处理。
//
// 旧实现 readLoop + claimLoop 双协程各自 handle：失败消息 60s 后才重投，
// 期间后续消息已经处理完，于是 run.knowledge.restricted 晚于 delta 生效（群聊泄露正文）。
// 这条用例把 claim/poll 压到毫秒级，断言「顺序严格」而不是「最终都处理了」。
func TestRedisStreams_FailedMessageKeepsOrder(t *testing.T) {
	rdb := testClient(t)
	topic := "sb-test-order-retry-" + time.Now().Format("150405.000000")
	t.Cleanup(func() { rdb.Del(context.Background(), topic, topic+":dlq") })

	pub, err := NewRedis(Config{Addr: testAddr(), Group: "g", Retry: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	for _, tag := range []string{"1", "2", "3"} {
		if err := pub.Publish(context.Background(), Message{Topic: topic, Tag: tag, Payload: []byte(tag)}); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var got []string
	failFirst := true
	cons, err := NewConsumer(Config{Addr: testAddr(), Group: "g", Retry: 10},
		[]Subscription{{Topic: topic}}, func(_ context.Context, m Message) error {
			mu.Lock()
			defer mu.Unlock()
			if m.Tag == "1" && failFirst {
				failFirst = false
				return context.DeadlineExceeded // 只失败一次，之后必须按序补上
			}
			got = append(got, m.Tag)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	cons.block = 50 * time.Millisecond
	cons.claim = 10 * time.Millisecond
	cons.poll = 20 * time.Millisecond
	if err := cons.Start(); err != nil {
		t.Fatal(err)
	}
	defer cons.Shutdown()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("三条消息都应最终被处理: %v", got)
	}
	if got[0] != "1" || got[1] != "2" || got[2] != "3" {
		t.Fatalf("失败消息必须保持队头顺序（不得被后续消息越过）: %v", got)
	}
	t.Logf("observed order: %v", got)
}

func TestMemory_PublishDelivers(t *testing.T) {
	bus := NewMemory()
	var got []Message
	bus.Subscribe(func(m Message) { got = append(got, m) })
	if err := bus.Publish(context.Background(), Message{Topic: "t", Tag: "run.succeeded", Key: "r1"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Tag != "run.succeeded" {
		t.Fatalf("投递失败: %+v", got)
	}
}

func TestDisabledWithoutAddr(t *testing.T) {
	pub, err := NewRedis(Config{})
	if err != nil || pub != nil {
		t.Fatalf("空地址应返回 (nil,nil): %v %v", pub, err)
	}
	cons, err := NewConsumer(Config{}, []Subscription{{Topic: "x"}}, func(context.Context, Message) error { return nil })
	if err != nil || cons != nil {
		t.Fatalf("空地址应返回 (nil,nil): %v %v", cons, err)
	}
}
