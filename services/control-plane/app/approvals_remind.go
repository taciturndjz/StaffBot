package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"staffbot/services/control-plane/domain"
)

// 「催促审批」：申请人把还没处理的申请催到审批人 IM 上。
//
// 三条硬约束：
//   1. 只能催自己的、还在 pending 的单（他人 403/404，已处理 409）；
//   2. 候选人**完全由后端**按当前步骤 + 权限矩阵算（EA 恒可批；非 EA 只认该步骤的 assignee），
//      提交时二次校验，前端传无权 ID 直接 403；
//   3. 同一单 × 同一审批人 10 分钟冷却，且只在**送达之后**才写冷却（失败可立即重试）。

const (
	remindCooldown = 10 * time.Minute
	remindNoteMax  = 120 // 附言上限（按字符）
	remindMaxIDs   = 20
)

// RemindCandidate 是「当前步骤有权限审批的人」。
type RemindCandidate struct {
	MemberID             string `json:"member_id"`
	Name                 string `json:"name"`
	Role                 string `json:"role"`      // enterprise_admin | admin | member
	TeamName             string `json:"team_name"` // 展示用；空=未分组
	IMBound              bool   `json:"im_bound"`
	BindingNote          string `json:"binding_note,omitempty"` // 无法确认时的原因（不静默）
	CooldownRemainingSec int    `json:"cooldown_remaining_sec"`
}

type RemindNotice struct {
	MemberID string `json:"member_id"`
	Name     string `json:"name"`
}

type RemindCooldownItem struct {
	MemberID     string `json:"member_id"`
	Name         string `json:"name"`
	RemainingSec int    `json:"remaining_sec"`
}

type RemindFailure struct {
	MemberID string `json:"member_id"`
	Name     string `json:"name"`
	Reason   string `json:"reason"`
}

type RemindResult struct {
	Sent            []RemindNotice       `json:"sent"`
	SkippedCooldown []RemindCooldownItem `json:"skipped_cooldown"`
	Failed          []RemindFailure      `json:"failed"`
}

// remindCooldownKey 是跨副本共享的催办冷却键（10 分钟 TTL）。
//
// 旧实现是进程内 map：3 副本 = 用户能连催 3 次，产品承诺的「10 分钟」形同虚设。
func remindCooldownKey(approvalID, memberID string) string {
	return "sb:remind:" + approvalID + ":" + memberID
}

// remindGuard 是「这张单现在能不能催」的唯一判定：404 → 403 → 409。
func (s *Service) remindGuard(ctx context.Context, p domain.Principal, approvalID string) (*domain.Approval, error) {
	ap, err := s.Store.GetApproval(ctx, p.TenantID, approvalID)
	if err != nil {
		return nil, ErrNotFound // 跨租户也走这里：不泄露存在性
	}
	if ap.ApplicantID != p.MemberID {
		return nil, Err(403, "SB-AUTHZ-1002", "只能催办自己发起的申请")
	}
	if ap.Status != "pending" {
		return nil, Err(409, "SB-CP-1004", "申请单已处理，无需催办")
	}
	return ap, nil
}

// remindCandidateMembers 计算合法审批人集合（与 DecideApproval 的判定逐条对齐）：
//   - 企业管理员恒可批（兜底池）；
//   - 团队管理员仅当自己是该单的 assignee 才可批；
//   - 两者都必须持有 approval.decide（静态角色矩阵）；
//   - 排除申请人本人（不能审批/催办自己）。
func (s *Service) remindCandidateMembers(ctx context.Context, ap *domain.Approval) ([]domain.Member, error) {
	all, err := s.Store.ListMembers(ctx, ap.TenantID)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Member, 0, len(all))
	for i := range all {
		m := &all[i]
		if m.Status != "active" || m.ID == ap.ApplicantID {
			continue
		}
		if !m.IsEnterpriseAdmin() && (ap.AssigneeID == "" || m.ID != ap.AssigneeID) {
			continue
		}
		if !domain.RolesHavePermission(m.Roles, domain.PermApprovalDecide) {
			continue
		}
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool {
		// 企业管理员排前面（他们是兜底池），其余按姓名。
		if out[i].IsEnterpriseAdmin() != out[j].IsEnterpriseAdmin() {
			return out[i].IsEnterpriseAdmin()
		}
		return out[i].DisplayName < out[j].DisplayName
	})
	return out, nil
}

// RemindCandidates 返回「当前步骤谁有权限审批」+ IM 绑定状态 + 冷却剩余时间。
func (s *Service) RemindCandidates(ctx context.Context, p domain.Principal, approvalID string) ([]RemindCandidate, error) {
	ap, err := s.remindGuard(ctx, p, approvalID)
	if err != nil {
		return nil, err
	}
	members, err := s.remindCandidateMembers(ctx, ap)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.ID)
	}
	bound, lookupNote := s.boundSet(ctx, p.TenantID, ids)
	out := make([]RemindCandidate, 0, len(members))
	for _, m := range members {
		remain := s.remindRemaining(ctx, approvalID, m.ID)
		c := RemindCandidate{
			MemberID: m.ID, Name: m.DisplayName, Role: m.PrimaryRole(), TeamName: m.TeamName,
			IMBound: bound[m.ID], CooldownRemainingSec: int(remain.Seconds() + 0.5),
		}
		if !c.IMBound {
			c.BindingNote = bindingNote(lookupNote)
		}
		out = append(out, c)
	}
	return out, nil
}

// boundSet 批量查绑定：查不到/网关不可用时返回空集合 + 原因，由调用方标「未绑定」而不是假装成功。
func (s *Service) boundSet(ctx context.Context, tenantID string, memberIDs []string) (map[string]bool, string) {
	out := map[string]bool{}
	if len(memberIDs) == 0 {
		return out, ""
	}
	if s.Notify == nil {
		return out, "未配置 IM 网关，无法确认绑定状态"
	}
	list, err := s.Notify.BoundMembers(ctx, tenantID, memberIDs)
	if err != nil {
		s.Log.Warn("remind: lookup IM bindings failed", "err", err)
		return out, "无法确认绑定状态（IM 网关不可用）"
	}
	for _, id := range list {
		out[id] = true
	}
	return out, ""
}

// bindingNote 只在「查不到绑定」时调用：优先给出网关侧原因，否则给可执行的下一步。
func bindingNote(lookupNote string) string {
	if lookupNote != "" {
		return lookupNote
	}
	return "对方未绑定 IM（需先在控制台绑定个人 IM 身份）"
}

// Remind 逐人发定向私聊并如实汇报：送达 / 冷却跳过 / 失败（含原因）。
func (s *Service) Remind(ctx context.Context, p domain.Principal, approvalID string, approverIDs []string, note string) (*RemindResult, error) {
	ap, err := s.remindGuard(ctx, p, approvalID)
	if err != nil {
		return nil, err
	}
	ids := dedupeIDs(approverIDs)
	if len(ids) == 0 {
		return nil, Err(422, "SB-REQ-1002", "请至少选择一位审批人")
	}
	if len(ids) > remindMaxIDs {
		return nil, Err(422, "SB-REQ-1002", fmt.Sprintf("一次最多催促 %d 人", remindMaxIDs))
	}
	note = strings.TrimSpace(note)
	if n := len([]rune(note)); n > remindNoteMax {
		return nil, Err(422, "SB-REQ-1002", fmt.Sprintf("附言最多 %d 字（当前 %d 字）", remindNoteMax, n))
	}
	if s.Notify == nil {
		return nil, Err(503, "SB-NOTIFY-1001", "未配置 IM 网关，无法发送催办")
	}

	members, err := s.remindCandidateMembers(ctx, ap)
	if err != nil {
		return nil, err
	}
	legal := make(map[string]domain.Member, len(members))
	for _, m := range members {
		legal[m.ID] = m
	}
	for _, id := range ids {
		if _, ok := legal[id]; !ok {
			// 二次校验：前端可以传任意 ID，绝不能借此骚扰无关成员。
			return nil, Err(403, "SB-AUTHZ-1002", "只能催促该步骤的合法审批人（已阻止越权成员）")
		}
	}

	title, body := remindMessage(ap, p, note)
	res := &RemindResult{Sent: []RemindNotice{}, SkippedCooldown: []RemindCooldownItem{}, Failed: []RemindFailure{}}

	type job struct {
		m domain.Member
	}
	jobs := make([]job, 0, len(ids))
	for _, id := range ids {
		m := legal[id]
		if d := s.remindRemaining(ctx, approvalID, id); d > 0 {
			res.SkippedCooldown = append(res.SkippedCooldown, RemindCooldownItem{
				MemberID: m.ID, Name: m.DisplayName, RemainingSec: int(d.Seconds() + 0.5),
			})
			continue
		}
		jobs = append(jobs, job{m: m})
	}

	// 受控并发：4 路 + 每人 6s 上限（im-gateway 挂了也不会拖死 HTTP 请求）。
	sem := make(chan struct{}, 4)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(m domain.Member) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				res.Failed = append(res.Failed, RemindFailure{MemberID: m.ID, Name: m.DisplayName, Reason: "请求已取消"})
				mu.Unlock()
				return
			}
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
			defer cancel()
			err := s.Notify.NotifyMember(sendCtx, ap.TenantID, m.ID, title, body, "/#/approvals/publish")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.Failed = append(res.Failed, RemindFailure{MemberID: m.ID, Name: m.DisplayName, Reason: remindFailReason(err)})
				return
			}
			// 只在送达之后写冷却：发送失败必须允许立刻重试。
			// 只在**送达成功之后**写冷却：先写再发的话，发送失败会变成
			// 「系统故障转嫁成用户 10 分钟不能再催」。
			s.remindMark(ctx, approvalID, m.ID)
			res.Sent = append(res.Sent, RemindNotice{MemberID: m.ID, Name: m.DisplayName})
		}(j.m)
	}
	wg.Wait()

	sortNotices(res)
	s.audit(ctx, p, "approval.remind", "approval", approvalID, "allow", map[string]any{
		"target_approver_ids": ids,
		"delivered_ids":       noticeIDs(res.Sent),
		"failed_ids":          failureIDs(res.Failed),
		"cooldown_ids":        cooldownIDs(res.SkippedCooldown),
		"note_len":            len([]rune(note)),
	})
	return res, nil
}

// remindWindow 由 New 注入（全仓只有 New 构造 Service）。
// remindRemaining 返回剩余冷却；存储故障时按「无冷却」放行（软约束，不是安全边界）。
func (s *Service) remindRemaining(ctx context.Context, approvalID, memberID string) time.Duration {
	if s.Cool == nil {
		return 0
	}
	d, err := s.Cool.Remaining(ctx, remindCooldownKey(approvalID, memberID))
	if err != nil {
		s.Log.Warn("remind cooldown read failed (fail-open)", "approval", approvalID, "err", err)
		return 0
	}
	return d
}

func (s *Service) remindMark(ctx context.Context, approvalID, memberID string) {
	if s.Cool == nil {
		return
	}
	if err := s.Cool.Mark(ctx, remindCooldownKey(approvalID, memberID), remindCooldown); err != nil {
		s.Log.Warn("remind cooldown write failed", "approval", approvalID, "err", err)
	}
}

func remindMessage(ap *domain.Approval, p domain.Principal, note string) (title, body string) {
	kind := approvalKindLabel(ap.Kind)
	applicant := firstNonEmpty(ap.ApplicantName, "同事")
	title = fmt.Sprintf("【审批催办】%s 催促您处理「%s」", applicant, kind)
	var b strings.Builder
	fmt.Fprintf(&b, "事项：%s\n申请人：%s\n", kind, applicant)
	b.WriteString("本单为多审批人或签，任意一人通过即可。\n")
	if note != "" {
		b.WriteString("附言：" + note + "\n")
	}
	// 单步审批没有 SLA 列，不要在文案里编一个截止时间（骗审批人）。
	b.WriteString("请打开控制台「审批中心 · 待我审批」尽快处理。")
	return title, b.String()
}

// approvalKindLabel 是「申请类型 → 人话」的唯一映射（IM 通知与催办共用）。
func approvalKindLabel(kind string) string {
	switch kind {
	case kindPublish:
		return "Agent 上线审批"
	case kindChannel:
		return "IM 渠道绑定审批"
	case kindShare:
		return "共享范围审批"
	}
	return kind
}

func remindFailReason(err error) string {
	var ae *AppError
	if errors.As(err, &ae) {
		if ae.Code == "SB-NOTIFY-1002" || ae.Status == 409 {
			return "对方未绑定 IM"
		}
		return ae.Message
	}
	return err.Error()
}

func dedupeIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func sortNotices(res *RemindResult) {
	sort.Slice(res.Sent, func(i, j int) bool { return res.Sent[i].Name < res.Sent[j].Name })
	sort.Slice(res.Failed, func(i, j int) bool { return res.Failed[i].Name < res.Failed[j].Name })
	sort.Slice(res.SkippedCooldown, func(i, j int) bool { return res.SkippedCooldown[i].Name < res.SkippedCooldown[j].Name })
}

func noticeIDs(list []RemindNotice) []string {
	out := make([]string, 0, len(list))
	for _, n := range list {
		out = append(out, n.MemberID)
	}
	return out
}

func failureIDs(list []RemindFailure) []string {
	out := make([]string, 0, len(list))
	for _, n := range list {
		out = append(out, n.MemberID)
	}
	return out
}

func cooldownIDs(list []RemindCooldownItem) []string {
	out := make([]string, 0, len(list))
	for _, n := range list {
		out = append(out, n.MemberID)
	}
	return out
}
