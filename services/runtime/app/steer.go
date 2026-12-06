package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	kitredis "staffbot/kit/redis"
	"staffbot/services/runtime/domain"
)

// 纠偏（Steering）的服务侧约束。队列实现是 kit/redis.Queue（有界 + TTL + 原子 Drain）。
const (
	SteerQueuePrefix = "sb:steer:"
	// SteerMaxRunes 与聊天输入框同口径：更长是「重写需求」，该重开一个 run。
	SteerMaxRunes = 4000
)

// 纠偏的 4 种结果（对外映射 200/409/429/404）。
const (
	SteerQueued     = "QUEUED"
	SteerNotRunning = "NOT_RUNNING"
	SteerQueueFull  = "QUEUE_FULL"
	SteerNotFound   = "NOT_FOUND"
)

type SteerInput struct {
	TenantID  string
	RunID     string
	Text      string
	ActorID   string
	IsAdmin   bool // 租户管理员可对他人 run 纠偏（与 Resume 的审批人语义一致）
	Principal []byte
}

type SteerOutput struct {
	Accepted   bool
	Status     string
	QueueDepth int
	Message    string
}

// Steer 把一句补充/纠偏入队到运行中的 run。
//
// 顺序（每一步都不能省）：
//  1. 租户不符 → NOT_FOUND（不泄露存在性）
//  2. 归属不符且非管理员 → NOT_FOUND（跨成员也按不存在处理，避免探测他人 run 状态）
//  3. run 不在 running → NOT_RUNNING（409：任务已结束，话没地方去）
//  4. 队列满 → QUEUE_FULL（429：太多人在指挥这一轮）
func (s *Service) Steer(ctx context.Context, in SteerInput) (SteerOutput, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return SteerOutput{Status: SteerNotFound}, errors.New("纠偏内容不能为空")
	}
	if n := len([]rune(text)); n > SteerMaxRunes {
		return SteerOutput{Status: SteerNotFound}, errors.New("纠偏内容过长（上限 4000 字）")
	}
	run, err := s.Store.GetRun(ctx, in.RunID)
	if err != nil {
		return SteerOutput{Status: SteerNotFound}, nil
	}
	if in.TenantID != "" && run.TenantID != in.TenantID {
		return SteerOutput{Status: SteerNotFound}, nil
	}
	if !in.IsAdmin && in.ActorID != "" && !runOwnedBy(run, in.ActorID) {
		return SteerOutput{Status: SteerNotFound}, nil
	}
	if run.Status != domain.Running {
		return SteerOutput{Status: SteerNotRunning,
			Message: "任务已结束或已暂停，纠偏只能在运行中注入"}, nil
	}
	depth, err := s.SteerQueue.Push(ctx, SteerQueuePrefix+run.ID, text)
	if err != nil {
		if errors.Is(err, kitredis.ErrQueueFull) {
			return SteerOutput{Status: SteerQueueFull,
				Message: "纠偏队列已满（最多 20 条），请等模型处理完当前指令"}, nil
		}
		return SteerOutput{}, err
	}
	return SteerOutput{Accepted: true, Status: SteerQueued, QueueDepth: depth}, nil
}

// runOwnedBy 判断 run 的发起人是否是该成员（principal 里 memberId/member_id 两种写法都认）。
func runOwnedBy(run *domain.Run, memberID string) bool {
	if memberID == "" {
		return false
	}
	var pr struct {
		MemberID  string `json:"memberId"`
		MemberID2 string `json:"member_id"`
	}
	_ = json.Unmarshal(run.Principal, &pr)
	owner := pr.MemberID
	if owner == "" {
		owner = pr.MemberID2
	}
	return owner != "" && owner == memberID
}

// drainSteering 是 Harness 的 PullSteering 实现：拉一次即清空（队列侧原子）。
// 读失败时返回空而不是报错：纠偏是增强能力，拉不到不该把整个 run 打挂。
func (s *Service) drainSteering(ctx context.Context, runID string) []string {
	if s.SteerQueue == nil {
		return nil
	}
	msgs, err := s.SteerQueue.Drain(ctx, SteerQueuePrefix+runID)
	if err != nil {
		s.Log.Warn("drain steering failed", "run", runID, "err", err)
		return nil
	}
	return msgs
}
