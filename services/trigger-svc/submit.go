package triggersvc

import (
	"context"
	"fmt"
	"time"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	runtimev1 "staffbot/contracts/gen/go/staffbot/runtime/v1"

	"staffbot/kit/discovery"
)

// SubmitRun 是一次定时触发的实际执行：向 runtime 提交一轮对话。
// source=trigger 让下游能区分「人发起」与「定时发起」，审计可追溯。
func (s *Service) SubmitRun(ctx context.Context, sch Schedule, occurrence time.Time) (string, error) {
	addr := s.RuntimeAddr
	if addr == "" {
		return "", fmt.Errorf("未配置 runtime 地址")
	}
	conn, err := discovery.DialGRPC(addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	// 单次提交必须带超时：否则 runtime 不可达时 SubmitTurn 会一直挂住，
	// 整个 tick 卡死（后续任务全被饿死），重试退避也就永远触发不到。
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cli := runtimev1.NewRunServiceClient(conn)
	prompt := sch.Prompt
	if prompt == "" {
		prompt = "按既定职责执行本次定时任务，并给出结论。"
	}
	resp, err := cli.SubmitTurn(ctx, &runtimev1.SubmitTurnRequest{
		IdempotencyKey: "sched:" + sch.ID + ":" + occurrence.UTC().Format(time.RFC3339),
		Principal:      &commonv1.Principal{TenantId: sch.TenantID, MemberId: sch.CreatedBy},
		EmployeeId:     sch.EmployeeID,
		// 任务钉住的版本要跟着走：不传等于"永远跑当前已发布版本"，用户锁的版本被静默换掉。
		VersionSelector: sch.VersionID,
		ConversationKey: "schedule|" + sch.ID,
		Text:            prompt,
		Source:          "trigger",
	})
	if err != nil {
		loggerOf(s.Log).Error("submit turn failed", "schedule", sch.ID, "addr", addr, "err", err)
		return "", err
	}
	if resp.GetRunId() == "" {
		loggerOf(s.Log).Error("submit turn returned empty run id", "schedule", sch.ID, "addr", addr)
		return "", fmt.Errorf("runtime 未返回 run_id")
	}
	loggerOf(s.Log).Info("scheduled run submitted", "schedule", sch.ID, "run", resp.GetRunId(), "occurrence", occurrence.Format(time.RFC3339))
	return resp.GetRunId(), nil
}
