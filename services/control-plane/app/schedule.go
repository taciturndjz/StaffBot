package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"staffbot/contracts/dsl"
	"staffbot/services/control-plane/domain"
)

// ScheduleInput 是创建定时任务的入参（表单/可视化频率二选一）。
type ScheduleInput struct {
	ID       string       `json:"id"`
	Title    string       `json:"title"`
	Schedule dsl.Schedule `json:"schedule"`
	Prompt   string       `json:"prompt"`
}

// ScheduleView 是对外返回的定时任务。
type ScheduleView struct {
	ID         string       `json:"id"`
	EmployeeID string       `json:"employee_id"`
	Cron       string       `json:"cron"`
	Timezone   string       `json:"timezone"`
	Mode       string       `json:"mode"`
	Prompt     string       `json:"prompt"`
	Title      string       `json:"title,omitempty"`
	Visibility string       `json:"visibility,omitempty"`
	ClonedFrom string       `json:"cloned_from,omitempty"`
	Status     string       `json:"status"`
	NextRunAt  string       `json:"next_run_at"`
	LastRunAt  string       `json:"last_run_at,omitempty"`
	LastError  string       `json:"last_error,omitempty"`
	Schedule   dsl.Schedule `json:"schedule"`
}

// TriggerPort 是 trigger-svc 的客户端端口（测试注入 fake）。
type TriggerPort interface {
	List(ctx context.Context, tenantID, employeeID string) ([]ScheduleView, error)
	Upsert(ctx context.Context, tenantID, memberID string, sv ScheduleView) (*ScheduleView, error)
	SetStatus(ctx context.Context, tenantID, id, status string) error
	Delete(ctx context.Context, tenantID, id string) error
	// 广场与复制（团队/个人共享定时任务）
	ListMine(ctx context.Context, tenantID, memberID string) ([]ScheduleView, error)
	ListPlaza(ctx context.Context, tenantID string) ([]ScheduleView, error)
	SetVisibility(ctx context.Context, tenantID, memberID, id, visibility string) error
	Clone(ctx context.Context, tenantID, memberID, id, employeeID string) (*ScheduleView, error)
}

// SetTrigger 由装配根注入；未注入时定时任务接口直接失败（不静默当成功）。
func (s *Service) SetTrigger(t TriggerPort) {
	s.Trigger = t
	// HTTPTrigger 同时实现 TriggerAdmin（H2 的 webhook/logs/preview 走它）。
	if raw, ok := t.(TriggerAdmin); ok {
		s.TriggerRaw = raw
	}
}

// HTTPTrigger 通过内网 HTTP 调 trigger-svc。
type HTTPTrigger struct {
	BaseURL string
	Secret  string
	HTTP    *http.Client
}

func (t *HTTPTrigger) do(ctx context.Context, method, path string, tenantID, memberID string, body any) ([]byte, int, error) {
	return internalCall(ctx, method, t.BaseURL, path, t.Secret,
		map[string]string{"X-SB-Tenant": tenantID, "X-SB-Member": memberID}, t.HTTP, body)
}

func (t *HTTPTrigger) ListMine(ctx context.Context, tenantID, memberID string) ([]ScheduleView, error) {
	return t.getList(ctx, "/api/trg/v1/schedules/mine", tenantID, memberID)
}

func (t *HTTPTrigger) ListPlaza(ctx context.Context, tenantID string) ([]ScheduleView, error) {
	return t.getList(ctx, "/api/trg/v1/schedules/plaza", tenantID, "")
}

func (t *HTTPTrigger) getList(ctx context.Context, path, tenantID, memberID string) ([]ScheduleView, error) {
	raw, code, err := t.do(ctx, http.MethodGet, path, tenantID, memberID, nil)
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return nil, ae
		}
		return nil, Err(503, "SB-TRG-1001", "定时任务服务暂不可用")
	}
	var out []ScheduleView
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (t *HTTPTrigger) SetVisibility(ctx context.Context, tenantID, memberID, id, visibility string) error {
	raw, code, err := t.do(ctx, http.MethodPut, "/api/trg/v1/schedules/"+id+"/visibility", tenantID, memberID,
		map[string]string{"visibility": visibility})
	if err != nil {
		return err
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return ae
		}
		return Err(404, "SB-AUTHZ-1003", "任务不存在或不是你的")
	}
	return nil
}

func (t *HTTPTrigger) Clone(ctx context.Context, tenantID, memberID, id, employeeID string) (*ScheduleView, error) {
	raw, code, err := t.do(ctx, http.MethodPost, "/api/trg/v1/schedules/"+id+"/clone", tenantID, memberID,
		map[string]string{"employee_id": employeeID})
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return nil, ae
		}
		return nil, Err(404, "SB-AUTHZ-1003", "任务不存在或不可复制")
	}
	var out ScheduleView
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (t *HTTPTrigger) List(ctx context.Context, tenantID, employeeID string) ([]ScheduleView, error) {
	raw, code, err := t.do(ctx, http.MethodGet, "/api/trg/v1/schedules?employee_id="+employeeID, tenantID, "", nil)
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return nil, ae
		}
		return nil, Err(503, "SB-TRG-1001", "定时任务服务暂不可用")
	}
	var out []ScheduleView
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (t *HTTPTrigger) Upsert(ctx context.Context, tenantID, memberID string, sv ScheduleView) (*ScheduleView, error) {
	raw, code, err := t.do(ctx, http.MethodPost, "/api/trg/v1/schedules", tenantID, memberID, map[string]any{
		"id": sv.ID, "tenant_id": tenantID, "employee_id": sv.EmployeeID,
		"version_id": "", "prompt": sv.Prompt, "status": sv.Status, "schedule": sv.Schedule,
		"title": sv.Title, "visibility": sv.Visibility,
	})
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		// 上游给了 SB-TRG-* 就用它的状态码与文案（cron 非法 = 422，配额超限 = 429…）。
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return nil, ae
		}
		return nil, Err(422, "SB-CP-1019", "调度配置不合法："+string(raw))
	}
	var out ScheduleView
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (t *HTTPTrigger) SetStatus(ctx context.Context, tenantID, id, status string) error {
	raw, code, err := t.do(ctx, http.MethodPut, "/api/trg/v1/schedules/"+id+"/status", tenantID, "", map[string]string{"status": status})
	if err != nil {
		return err
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return ae
		}
		return ErrNotFound
	}
	return nil
}

func (t *HTTPTrigger) Delete(ctx context.Context, tenantID, id string) error {
	raw, code, err := t.do(ctx, http.MethodDelete, "/api/trg/v1/schedules/"+id, tenantID, "", nil)
	if err != nil {
		return err
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return ae
		}
		return ErrNotFound
	}
	return nil
}

// ListSchedules 列出某 Agent 的定时任务（需能编辑该 Agent）。
func (s *Service) ListSchedules(ctx context.Context, p domain.Principal, employeeID string) ([]ScheduleView, error) {
	if err := s.canEdit(ctx, p, employeeID); err != nil {
		return nil, err
	}
	if s.Trigger == nil {
		return nil, Err(503, "SB-TRG-1001", "定时任务服务暂未启用")
	}
	return s.Trigger.List(ctx, p.TenantID, employeeID)
}

// SaveSchedule 校验 cron → 落 trigger-svc。
func (s *Service) SaveSchedule(ctx context.Context, p domain.Principal, employeeID string, in ScheduleInput) (*ScheduleView, error) {
	if err := s.canEdit(ctx, p, employeeID); err != nil {
		return nil, err
	}
	if _, err := s.Store.GetEmployee(ctx, p.TenantID, employeeID); err != nil {
		return nil, ErrNotFound
	}
	if _, err := in.Schedule.CronExpr(); err != nil {
		return nil, Err(422, "SB-CP-1019", "调度配置不合法："+err.Error())
	}
	if s.Trigger == nil {
		return nil, Err(503, "SB-TRG-1001", "定时任务服务暂未启用")
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = firstLine(in.Prompt, 24)
	}
	sv := ScheduleView{
		ID: in.ID, EmployeeID: employeeID, Prompt: in.Prompt, Status: "enabled",
		Title: title, Visibility: "private",
		Mode: in.Schedule.Mode, Timezone: in.Schedule.Timezone, Schedule: in.Schedule,
	}
	out, err := s.Trigger.Upsert(ctx, p.TenantID, p.MemberID, sv)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, p, "schedule.save", "employee", employeeID, "allow",
		map[string]any{"schedule_id": out.ID, "cron": out.Cron})
	return out, nil
}

// DeleteSchedule 删除定时任务。
func (s *Service) DeleteSchedule(ctx context.Context, p domain.Principal, id string) error {
	if s.Trigger == nil {
		return Err(503, "SB-TRG-1001", "定时任务服务暂未启用")
	}
	if err := s.Trigger.Delete(ctx, p.TenantID, id); err != nil {
		return ErrNotFound
	}
	s.audit(ctx, p, "schedule.delete", "schedule", id, "allow", nil)
	return nil
}

// ListMySchedules 跨 Agent 汇总「我创建的定时任务」。
func (s *Service) ListMySchedules(ctx context.Context, p domain.Principal) ([]ScheduleView, error) {
	if s.Trigger == nil {
		return nil, Err(503, "SB-TRG-1001", "定时任务服务暂未启用")
	}
	return s.Trigger.ListMine(ctx, p.TenantID, p.MemberID)
}

// ListPlazaSchedules 定时任务广场：全租户公开的任务（复制即用）。
func (s *Service) ListPlazaSchedules(ctx context.Context, p domain.Principal) ([]ScheduleView, error) {
	if s.Trigger == nil {
		return nil, Err(503, "SB-TRG-1001", "定时任务服务暂未启用")
	}
	return s.Trigger.ListPlaza(ctx, p.TenantID)
}

// SetScheduleVisibility 发布/下线自己的定时任务到广场。
func (s *Service) SetScheduleVisibility(ctx context.Context, p domain.Principal, id, visibility string) error {
	if visibility != "public" && visibility != "private" {
		return Err(422, "SB-REQ-1002", "visibility 只能是 public | private")
	}
	if s.Trigger == nil {
		return Err(503, "SB-TRG-1001", "定时任务服务暂未启用")
	}
	if err := s.Trigger.SetVisibility(ctx, p.TenantID, p.MemberID, id, visibility); err != nil {
		return err
	}
	s.audit(ctx, p, "schedule.visibility", "schedule", id, "allow", map[string]any{"visibility": visibility})
	return nil
}

// CloneSchedule 把广场上的任务复制到「我的 Agent」：复制 cron/时区/prompt，运行归属我自己。
func (s *Service) CloneSchedule(ctx context.Context, p domain.Principal, id, employeeID string) (*ScheduleView, error) {
	// 「复制到我的 Agent」要求目标确实归我（管理员也不行）：跨人定时运行会模糊审计与成本归属，
	// 需要别人的 Agent 请先走资产交接（employee.owner.transfer）。
	emp, err := s.Store.GetEmployee(ctx, p.TenantID, employeeID)
	if err != nil {
		return nil, ErrNotFound
	}
	if emp.OwnerID != p.MemberID {
		return nil, Err(403, "SB-AUTHZ-1002", "只能复制到自己创建的 Agent")
	}
	if err := s.canEdit(ctx, p, employeeID); err != nil {
		return nil, err
	}
	if s.Trigger == nil {
		return nil, Err(503, "SB-TRG-1001", "定时任务服务暂未启用")
	}
	out, err := s.Trigger.Clone(ctx, p.TenantID, p.MemberID, id, employeeID)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, p, "schedule.clone", "employee", employeeID, "allow", map[string]any{"schedule_id": out.ID, "from": id})
	return out, nil
}

// firstLine 取提示词首行前 n 个字符作为任务标题（不给标题时的兜底，避免广场里一片「(无标题)」）。
func firstLine(s string, n int) string {
	line := strings.TrimSpace(s)
	if i := strings.IndexByte(line, 10); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	r := []rune(line)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	if line == "" {
		return "定时任务"
	}
	return line
}
