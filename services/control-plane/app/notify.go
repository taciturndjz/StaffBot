package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

// Notifier 是 IM 通知端口（实现：im-gateway /im/v1/notify）。
// 通知是旁路：失败只 WARN + 审计，绝不回滚审批（designs Phase2 im-notify-schedule §3）。
type Notifier interface {
	Notify(ctx context.Context, tenantID, channelID, chatID, memberID, title, body, url string) error
	// NotifyMember 不指定渠道：由 im-gateway 挑该成员最近的有效绑定（催办用）。
	NotifyMember(ctx context.Context, tenantID, memberID, title, body, url string) error
	// BoundMembers 批量查绑定状态；未绑定的成员不会出现在结果里（催办候选要如实标注）。
	BoundMembers(ctx context.Context, tenantID string, memberIDs []string) ([]string, error)
}

// SetNotifier 由装配根注入。
func (s *Service) SetNotifier(n Notifier) { s.Notify = n }

// HTTPNotifier 通过内网 HTTP 调 im-gateway；共享密钥头防止被外部调用。
type HTTPNotifier struct {
	BaseURL string
	Secret  string
	HTTP    *http.Client
}

func (n *HTTPNotifier) Notify(ctx context.Context, tenantID, channelID, chatID, memberID, title, body, url string) error {
	if n.BaseURL == "" {
		return nil
	}
	_, code, err := internalCall(ctx, http.MethodPost, n.BaseURL, "/im/v1/notify", n.Secret, nil, n.HTTP,
		map[string]string{"tenant_id": tenantID, "channel_id": channelID, "chat_id": chatID,
			"member_id": memberID, "title": title, "body": body, "url": url})
	if err != nil {
		return err
	}
	if code >= 300 {
		return &AppError{Status: code, Code: "SB-NOTIFY-1001", Message: "IM 通知发送失败"}
	}
	return nil
}

// NotifyMember 实现 Notifier：定向私聊（未绑定 → SB-NOTIFY-1002/409，绝不改群发）。
func (n *HTTPNotifier) NotifyMember(ctx context.Context, tenantID, memberID, title, body, url string) error {
	if n.BaseURL == "" {
		return &AppError{Status: 503, Code: "SB-NOTIFY-1001", Message: "未配置 IM 网关"}
	}
	_, code, err := internalCall(ctx, http.MethodPost, n.BaseURL, "/im/v1/notify-member", n.Secret, nil, n.HTTP,
		map[string]string{"tenant_id": tenantID, "member_id": memberID, "title": title, "body": body, "url": url})
	if err != nil {
		return err
	}
	if code == http.StatusConflict {
		return &AppError{Status: 409, Code: "SB-NOTIFY-1002", Message: "对方未绑定 IM"}
	}
	if code >= 300 {
		return &AppError{Status: code, Code: "SB-NOTIFY-1001", Message: "IM 催办发送失败"}
	}
	return nil
}

// BoundMembers 实现 Notifier：批量查绑定状态（网关不可用时返回错误，由调用方如实标注）。
func (n *HTTPNotifier) BoundMembers(ctx context.Context, tenantID string, memberIDs []string) ([]string, error) {
	if n.BaseURL == "" || len(memberIDs) == 0 {
		return nil, nil
	}
	raw, code, err := internalCall(ctx, http.MethodPost, n.BaseURL, "/im/v1/bindings/lookup", n.Secret, nil, n.HTTP,
		map[string]any{"tenant_id": tenantID, "member_ids": memberIDs})
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		return nil, &AppError{Status: code, Code: "SB-NOTIFY-1001", Message: "IM 绑定查询失败"}
	}
	var out struct {
		Bound []string `json:"bound"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Bound, nil
}

// ListNotifyConfigs 返回通知出口列表。
func (s *Service) ListNotifyConfigs(ctx context.Context, p domain.Principal) ([]domain.IMNotifyConfig, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	return s.Store.ListNotifyConfigs(ctx, p.TenantID)
}

// SaveNotifyConfig 新增/更新一条通知出口（按 channel+chat 幂等）。
func (s *Service) SaveNotifyConfig(ctx context.Context, p domain.Principal, in domain.IMNotifyConfig) (*domain.IMNotifyConfig, error) {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.ChannelID) == "" {
		return nil, Err(422, "SB-CP-1012", "请选择一个 IM 渠道")
	}
	in.ID, in.TenantID = idgen.New(), p.TenantID
	if existing, err := s.Store.ListNotifyConfigs(ctx, p.TenantID); err == nil {
		for _, c := range existing {
			if c.ChannelID == in.ChannelID && c.ChatID == in.ChatID {
				in.ID = c.ID
			}
		}
	}
	if err := s.Store.UpsertNotifyConfig(ctx, &in); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "notify.config.save", "im_notify_config", in.ID, "allow",
		map[string]any{"channel_id": in.ChannelID, "chat_id": in.ChatID, "enabled": in.Enabled})
	return &in, nil
}

// DeleteNotifyConfig 删除通知出口。
func (s *Service) DeleteNotifyConfig(ctx context.Context, p domain.Principal, id string) error {
	if err := s.gate(ctx, p, domain.PermMemberManage, "", "", "", ""); err != nil {
		return err
	}
	if err := s.Store.DeleteNotifyConfig(ctx, p.TenantID, id); err != nil {
		return ErrNotFound
	}
	s.audit(ctx, p, "notify.config.delete", "im_notify_config", id, "allow", nil)
	return nil
}

// notifySlots 限制并发通知数：审批高峰时不把 im-gateway 与 goroutine 数打爆。
var notifySlots = make(chan struct{}, 4)

// notifyApprovalAsync 是审批链路上的唯一调用方式：通知是旁路，绝不能挂在 HTTP 请求链上。
// 限流信号量 + 6s 超时 + 失败 WARN/审计（禁止静默丢弃）；拿不到槽位也不阻塞请求方。
func (s *Service) notifyApprovalAsync(p domain.Principal, a *domain.Approval, phase string) {
	if s.Notify == nil || a == nil {
		return
	}
	ap := *a
	pCopy := p
	go func() {
		select {
		case notifySlots <- struct{}{}:
			defer func() { <-notifySlots }()
		case <-time.After(3 * time.Second):
			s.Log.Warn("im notify skipped: concurrency saturated", "approval", ap.ID, "phase", phase)
			s.audit(context.Background(), pCopy, "notify.failed", "approval", ap.ID, "deny",
				map[string]any{"phase": phase, "reason": "concurrency_saturated"})
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 6*time.Second)
		defer cancel()
		s.notifyApproval(ctx, pCopy, &ap, phase)
	}()
}

// notifyApproval 把审批事件推到所有启用的出口；逐条失败只记 warn。
// 返回是否至少有一条发成功（供调用方写入响应，便于观测）。
func (s *Service) notifyApproval(ctx context.Context, p domain.Principal, a *domain.Approval, phase string) bool {
	if s.Notify == nil {
		return false
	}
	configs, err := s.Store.ListNotifyConfigs(ctx, p.TenantID)
	if err != nil || len(configs) == 0 {
		return false
	}
	title, body, target := notifyText(a, phase)
	sent := false
	for _, c := range configs {
		if !c.Enabled {
			continue
		}
		if phase == "created" && !c.OnApprovalCreated {
			continue
		}
		if phase == "decided" && !c.OnApprovalDecided {
			continue
		}
		// 审批通知优先发给审批人；结果通知发给申请人。
		memberID := a.ApplicantID
		if phase == "created" {
			memberID = a.AssigneeID
		}
		if err := s.Notify.Notify(ctx, p.TenantID, c.ChannelID, c.ChatID, memberID, title, body, target); err != nil {
			s.Log.Warn("im notify failed", "approval", a.ID, "phase", phase, "channel", c.ChannelID, "err", err)
			s.audit(ctx, p, "notify.failed", "approval", a.ID, "deny",
				map[string]any{"phase": phase, "channel_id": c.ChannelID, "reason": err.Error()})
			continue
		}
		sent = true
	}
	return sent
}

// notifyText 生成通知文案：只放标题/申请人/事项，不放 diff 正文与凭据。
func notifyText(a *domain.Approval, phase string) (title, body, target string) {
	kind := approvalKindLabel(a.Kind)
	if phase == "created" {
		return "【待审批】" + kind,
			"申请人：" + firstNonEmpty(a.ApplicantName, "成员") + "；事项：" + kind + "。请在控制台「审批中心」处理。",
			"/#/approvals/publish"
	}
	status := map[string]string{"approved": "已通过", "rejected": "已驳回", "cancelled": "已撤回"}[a.Status]
	if status == "" {
		status = a.Status
	}
	text := "你在「" + kind + "」的申请" + status + "。"
	if a.ReviewComment != "" {
		text += "审批意见：" + a.ReviewComment
	}
	return "【审批结果】" + kind + status, text, "/#/approvals/mine"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
