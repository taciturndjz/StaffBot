package app

import (
	"context"
	"errors"
	"strings"

	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// 运行期读操作与运行审批（HITL）由 approval.decide / run.view 开关控制。

func (s *Service) PendingApprovals(ctx context.Context, p domain.Principal) ([]domain.PendingApproval, error) {
	if err := s.gate(ctx, p, domain.PermApprovalDecide, "", "", "", ""); err != nil {
		return nil, err
	}
	return s.RT.ListPending(ctx, p.TenantID, "", "pending")
}

// Conversations 列出「我」在某 Agent 下的会话历史。
// 隔离靠 member_id（runtime 的 SQL 里是等值过滤），不是靠前端传什么；
// 换设备/清缓存后这是唯一能找回历史的入口，所以不额外要求 employee.use。
func (s *Service) Conversations(ctx context.Context, p domain.Principal, agentID string, limit int) ([]ports.Conversation, error) {
	if p.MemberID == "" || agentID == "" {
		return nil, Err(401, "SB-AUTH-1001", "未登录")
	}
	return s.RT.Conversations(ctx, p.TenantID, agentID, p.MemberID, limit)
}

// ConversationRuns 回放某个会话里「我」的 run（别人的 run 永远不在结果里）。
func (s *Service) ConversationRuns(ctx context.Context, p domain.Principal, agentID, key string, limit int) ([]ports.ConversationRun, error) {
	if p.MemberID == "" || agentID == "" || key == "" {
		return nil, Err(401, "SB-AUTH-1001", "未登录")
	}
	return s.RT.ConversationRuns(ctx, p.TenantID, agentID, key, p.MemberID, limit)
}

func (s *Service) GetRun(ctx context.Context, p domain.Principal, id string) (*domain.Run, error) {
	if err := s.allow(ctx, p, "run.view", "", ""); err != nil {
		return nil, err
	}
	return s.RT.GetRun(ctx, p.TenantID, id)
}

func (s *Service) ResumeRun(ctx context.Context, p domain.Principal, runID, taskID, decision string) (string, string, error) {
	// 审批权限分两种：持 approval.decide 可批任何单；否则只能批「自己发起的 run」
	//（网站「使用与测试」里的人工确认就属于后者），由 runtime 比对 principal 兜底。
	force := s.gate(ctx, p, domain.PermApprovalDecide, "", "", "", "") == nil
	result, toast, err := s.RT.Resume(ctx, p.TenantID, runID, taskID, decision, p.MemberID, force)
	if err != nil {
		return "", "", err
	}
	// 表单内容不合法 → 409，前端据此把原因显示出来。返回 200 会让 UI 以为提交成功、
	// 静默轮询一个永远不动的 paused run（用户看到的是「点了没反应」）。
	if result == "INVALID_FORM" {
		return result, toast, Err(409, "SB-RUN-4051", toast)
	}
	s.audit(ctx, p, "run.resume", "run", runID, decision, map[string]any{"task_id": taskID, "result": result})
	return result, toast, nil
}

// SteerRun 把运行中纠偏入队（只有发起人本人或持 approval.decide 的管理员可以插话）。
//
// 审计只记字符数：纠偏正文可能含用户隐私/内网细节，进审计库等于永久留存。
func (s *Service) SteerRun(ctx context.Context, p domain.Principal, runID, text string) (appSteerResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return appSteerResult{}, Err(422, "SB-RUN-1012", "纠偏内容不能为空")
	}
	if n := len([]rune(text)); n > 4000 {
		return appSteerResult{}, Err(422, "SB-RUN-1012", "纠偏内容过长（上限 4000 字）")
	}
	isAdmin := s.gate(ctx, p, domain.PermApprovalDecide, "", "", "", "") == nil
	status, depth, msg, err := s.RT.Steer(ctx, p.TenantID, runID, text, p.MemberID, isAdmin)
	if err != nil {
		return appSteerResult{}, err
	}
	switch status {
	case "NOT_FOUND":
		// 跨成员/跨租户都按「不存在」处理（不泄露他人 run 状态）。
		return appSteerResult{}, Err(404, "SB-RUN-1009", "运行不存在")
	case "NOT_RUNNING":
		return appSteerResult{}, Err(409, "SB-RUN-1010", pickText(msg, "任务已结束，纠偏只能在运行中注入"))
	case "QUEUE_FULL":
		return appSteerResult{}, Err(429, "SB-RUN-1011", pickText(msg, "纠偏队列已满，请稍后再试"))
	}
	s.audit(ctx, p, "run.steer", "run", runID, "allow", map[string]any{"chars": len([]rune(text))})
	return appSteerResult{Accepted: status == "QUEUED", Status: status, QueueDepth: depth, Message: msg}, nil
}

// appSteerResult 是纠偏的对外结果（与 OpenAPI SteerResult 对齐）。
type appSteerResult struct {
	Accepted   bool   `json:"accepted"`
	Status     string `json:"status"`
	QueueDepth int    `json:"queue_depth"`
	Message    string `json:"message,omitempty"`
}

func pickText(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// RunTrace 返回结构化轨迹（跨租户由 runtime 判 404，这里只透传）。
func (s *Service) RunTrace(ctx context.Context, p domain.Principal, runID string) (*ports.TraceView, error) {
	if err := s.allow(ctx, p, "run.view", "", ""); err != nil {
		return nil, err
	}
	tr, err := s.RT.Trace(ctx, p.TenantID, runID)
	if err != nil {
		// 不存在与跨租户都按 404 处理（不泄露存在性），别让它掉成 500。
		if errors.Is(err, domain.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return tr, nil
}
