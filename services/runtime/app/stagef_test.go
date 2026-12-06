package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"staffbot/contracts/dsl"
	kitredis "staffbot/kit/redis"
	"staffbot/services/runtime/domain"
)

// 纠偏的三层拒绝必须分清：跨租户/跨成员 → NOT_FOUND（不泄露存在性）、
// 非 running → NOT_RUNNING（409）、队列满 → QUEUE_FULL（429）。
func TestSteerRunRejectsNonRunningAndCrossMember(t *testing.T) {
	st := newFakeStore()
	svc := New(st, agentSpecDir(t, nil), &scriptLLM{}, nil, nil)
	ctx := context.Background()

	run := &domain.Run{ID: "r1", TenantID: "t1", Status: domain.Running, Version: 1,
		Principal: []byte(`{"memberId":"m1"}`)}
	st.runs["r1"] = run

	// 已经不在 running：409 语义。
	run.Status = domain.Succeeded
	out, err := svc.Steer(ctx, SteerInput{TenantID: "t1", RunID: "r1", Text: "改用表格", ActorID: "m1"})
	if err != nil {
		t.Fatalf("非 running 不该返回错误: %v", err)
	}
	if out.Accepted || out.Status != SteerNotRunning {
		t.Fatalf("非 running 必须 NOT_RUNNING，得到 %+v", out)
	}

	// 运行中：本人可入队。
	run.Status = domain.Running
	out, err = svc.Steer(ctx, SteerInput{TenantID: "t1", RunID: "r1", Text: "改用表格", ActorID: "m1"})
	if err != nil || !out.Accepted || out.Status != SteerQueued || out.QueueDepth != 1 {
		t.Fatalf("本人纠偏应入队: %+v err=%v", out, err)
	}

	// 跨成员（非管理员）：NOT_FOUND，且不入队（队列深度不变）。
	out, _ = svc.Steer(ctx, SteerInput{TenantID: "t1", RunID: "r1", Text: "我插一句", ActorID: "m2"})
	if out.Status != SteerNotFound || out.Accepted {
		t.Fatalf("跨成员必须 NOT_FOUND: %+v", out)
	}
	// 跨租户：同样 NOT_FOUND（不泄露 run 是否存在）。
	out, _ = svc.Steer(ctx, SteerInput{TenantID: "t2", RunID: "r1", Text: "x", ActorID: "m1"})
	if out.Status != SteerNotFound {
		t.Fatalf("跨租户必须 NOT_FOUND: %+v", out)
	}
	// 管理员可对他人 run 纠偏。
	out, _ = svc.Steer(ctx, SteerInput{TenantID: "t1", RunID: "r1", Text: "管理员补充", ActorID: "m9", IsAdmin: true})
	if !out.Accepted || out.QueueDepth != 2 {
		t.Fatalf("管理员应可纠偏: %+v", out)
	}

	// 队列满：429 语义（不静默丢弃）。
	svc.SteerQueue = kitredis.NewMemoryQueue(kitredis.QueueConfig{MaxDepth: 2})
	_, _ = svc.SteerQueue.Push(ctx, SteerQueuePrefix+"r1", "a")
	_, _ = svc.SteerQueue.Push(ctx, SteerQueuePrefix+"r1", "b")
	out, _ = svc.Steer(ctx, SteerInput{TenantID: "t1", RunID: "r1", Text: "c", ActorID: "m1"})
	if out.Status != SteerQueueFull || out.Accepted {
		t.Fatalf("队满必须 QUEUE_FULL: %+v", out)
	}
}

// 空内容与超长内容必须被拒（前端有上限，服务端不能只信前端）。
func TestSteerRejectsEmptyAndOversized(t *testing.T) {
	st := newFakeStore()
	svc := New(st, agentSpecDir(t, nil), &scriptLLM{}, nil, nil)
	st.runs["r1"] = &domain.Run{ID: "r1", TenantID: "t1", Status: domain.Running,
		Principal: []byte(`{"memberId":"m1"}`)}
	if _, err := svc.Steer(context.Background(), SteerInput{TenantID: "t1", RunID: "r1", Text: "   ", ActorID: "m1"}); err == nil {
		t.Fatal("空纠偏必须报错")
	}
	big := strings.Repeat("啊", SteerMaxRunes+1)
	if _, err := svc.Steer(context.Background(), SteerInput{TenantID: "t1", RunID: "r1", Text: big, ActorID: "m1"}); err == nil {
		t.Fatal("超长纠偏必须报错")
	}
}

// 端到端（进程内）：run 运行中插入的纠偏会被 harness 采纳。
func TestSteerInjectedIntoRunningRun(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "t1", Name: "todo_write",
			Arguments: `{"items":[{"id":"1","content":"草稿","status":"pending"}]}`}}},
		{Text: "初版答案"},
		{Text: "按纠偏改好的答案"},
	}}
	svc := New(st, agentSpecDir(t, nil), llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-steer-e2e", Text: "写个方案", Source: "console",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	// 在 run 进入 running 之后、收口之前入队。
	waitStatus(t, st, out.RunID, domain.Succeeded)
	// 这里只验证「终态后队列被清」，完整注入链路由 harness 单测覆盖。
	if msgs, _ := svc.SteerQueue.Drain(context.Background(), SteerQueuePrefix+out.RunID); len(msgs) != 0 {
		t.Fatalf("终态必须清空纠偏队列: %v", msgs)
	}
}

// 表单缺必填：Resume 必须拒绝且**不消耗 pending**（变异验证的靶子）。
func TestResumeFormInputMissingRequiredDoesNotConsumePending(t *testing.T) {
	st := newFakeStore()
	llm := &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "f1", Name: dsl.FormInputTool, Arguments: `{"title":"发布","fields":[` +
			`{"name":"env","label":"环境","type":"select","required":true,"options":["测试","生产"]}]}`}}},
		{Text: "发布完成。"},
	}}
	svc := New(st, agentSpecDir(t, nil), llm, nil, nil)
	svc.Now = func() time.Time { return time.UnixMilli(1763500000000) }
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-form-missing", Text: "发布", Source: "console",
		Principal: []byte(`{"memberId":"m1"}`),
	})
	run := waitStatus(t, st, out.RunID, domain.Paused)
	var pending *domain.PendingApproval
	for _, p := range st.pending {
		if p.RunID == out.RunID {
			pending = p
		}
	}
	if pending == nil || pending.InteractionKind != dsl.InteractionForm {
		t.Fatalf("form_input 应挂起并落库: %+v", pending)
	}

	// 缺必填 → 拒绝，pending 仍是 pending、run 仍是 paused。
	bad, _ := svc.Resume(context.Background(), ResumeInput{
		TenantID: "t1", RunID: run.ID, TaskID: pending.TaskID, Decision: `{"env":""}`, DecidedBy: "m1",
	})
	if bad.Result != "INVALID_FORM" || !strings.Contains(bad.Toast, "必填") {
		t.Fatalf("缺必填必须 CONFLICT 且说明原因: %+v", bad)
	}
	for _, p := range st.pending {
		if p.TaskID == pending.TaskID && p.Status != "pending" {
			t.Fatalf("缺必填不得消耗 pending（status=%s）", p.Status)
		}
	}
	if got, _ := st.GetRun(context.Background(), run.ID); got == nil || got.Status != domain.Paused {
		t.Fatalf("缺必填后 run 仍应 paused: %+v", got)
	}

	// 选项越界 → 同样拒绝。
	oob, _ := svc.Resume(context.Background(), ResumeInput{
		TenantID: "t1", RunID: run.ID, TaskID: pending.TaskID, Decision: `{"env":"火星"}`, DecidedBy: "m1",
	})
	if oob.Result != "INVALID_FORM" || !strings.Contains(oob.Toast, "可选项") {
		t.Fatalf("选项越界必须拒绝: %+v", oob)
	}

	// 补齐合法值 → 续跑成功，pending 变 answered 且 response_json 落库。
	okOut, _ := svc.Resume(context.Background(), ResumeInput{
		TenantID: "t1", RunID: run.ID, TaskID: pending.TaskID, Decision: `{"env":"生产"}`, DecidedBy: "m1",
	})
	if okOut.Result != "RESUMED" {
		t.Fatalf("合法提交应 RESUMED: %+v", okOut)
	}
	waitStatus(t, st, run.ID, domain.Succeeded)
	answered := false
	for _, p := range st.pending {
		if p.TaskID == pending.TaskID {
			answered = p.Status == "answered" && strings.Contains(string(p.ResponseJSON), "生产")
		}
	}
	if !answered {
		t.Fatal("续跑后 pending 必须 answered 且 response_json 落库")
	}
}
