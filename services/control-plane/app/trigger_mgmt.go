package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"staffbot/services/control-plane/domain"
)

// H2：Webhook 触发器管理 + 触发历史 + 定时预览（全部代理 trigger-svc，cp 不碰 trg schema）。

// TriggerLogView 是触发历史的一行。
type TriggerLogView struct {
	ID          string `json:"id"`
	SourceKind  string `json:"source_kind"`
	SourceID    string `json:"source_id"`
	EmployeeID  string `json:"employee_id,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Status      string `json:"status"`
	RunID       string `json:"run_id,omitempty"`
	Reason      string `json:"reason,omitempty"`
	TriggeredAt string `json:"triggered_at"`
}

// SchedulePreviewView 是预览结果。
type SchedulePreviewView struct {
	Cron     string   `json:"cron"`
	Mode     string   `json:"mode"`
	Timezone string   `json:"timezone"`
	NextRuns []string `json:"next_runs"`
	Degraded bool     `json:"degraded"`
	Summary  string   `json:"summary"`
}

// TriggerAdmin 是 trigger-svc 的「通用内网调用」端口（触发日志/定时预览用）。
type TriggerAdmin interface {
	Call(ctx context.Context, method, path, tenantID, memberID string, body any) ([]byte, int, error)
}

func (t *HTTPTrigger) Call(ctx context.Context, method, path, tenantID, memberID string, body any) ([]byte, int, error) {
	return t.do(ctx, method, path, tenantID, memberID, body)
}

// requireTrigger 保证 trigger-svc 已接入（没接入就 503，不假装成功）。
func (s *Service) requireTrigger() (TriggerAdmin, error) {
	if s.TriggerRaw == nil {
		return nil, Err(503, "SB-TRG-1001", "触发服务未配置")
	}
	return s.TriggerRaw, nil
}

// TriggerLogs 返回定时任务运行历史。
func (s *Service) TriggerLogs(ctx context.Context, p domain.Principal, sourceID string, limit int) ([]TriggerLogView, error) {
	t, err := s.requireTrigger()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	if sourceID != "" {
		q.Set("source_id", sourceID)
	}
	path := "/api/trg/v1/triggers/logs?" + q.Encode()
	raw, code, cerr := t.Call(ctx, http.MethodGet, path, p.TenantID, p.MemberID, nil)
	if cerr != nil {
		return nil, cerr
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return nil, ae
		}
		return nil, Err(503, "SB-TRG-1001", "触发服务暂不可用")
	}
	var out []TriggerLogView
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, Err(503, "SB-TRG-1001", "触发服务响应不是合法 JSON")
	}
	// 日志侧同样收口，否则他人 only_me Agent 的触发记录会从历史列表旁路泄露。
	if s.CanGovernAll(ctx, p) {
		return out, nil
	}
	kept := out[:0]
	for _, item := range out {
		if item.EmployeeID == "" {
			kept = append(kept, item)
			continue
		}
		emp, err := s.Store.GetEmployee(ctx, p.TenantID, item.EmployeeID)
		if err == nil && s.canView(ctx, p, emp) {
			kept = append(kept, item)
		}
	}
	return kept, nil
}

// PreviewSchedule 把自然语言/可视化周期翻成 cron（确定性解析，不调模型）。
func (s *Service) PreviewSchedule(ctx context.Context, p domain.Principal, text, mode, cron, tz string) (*SchedulePreviewView, error) {
	t, err := s.requireTrigger()
	if err != nil {
		return nil, err
	}
	raw, code, cerr := t.Call(ctx, http.MethodPost, "/api/trg/v1/schedules/preview", p.TenantID, p.MemberID,
		map[string]any{"text": text, "mode": mode, "cron": cron, "timezone": tz})
	if cerr != nil {
		return nil, cerr
	}
	if code == 422 {
		return nil, Err(422, "SB-TRG-1009", "无法识别这个定时描述，请改用可视化周期")
	}
	if code >= 300 {
		if ae := decodeUpstreamError(code, raw); ae != nil {
			return nil, ae
		}
		return nil, Err(503, "SB-TRG-1001", "触发服务暂不可用")
	}
	var out SchedulePreviewView
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, Err(503, "SB-TRG-1001", "触发服务响应不是合法 JSON")
	}
	return &out, nil
}
