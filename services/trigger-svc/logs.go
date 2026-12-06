package triggersvc

import (
	"context"
	"time"

	"staffbot/kit/idgen"
)

// TriggerLog 是 trg.trigger_log 的一行（定时任务运行日志）。
type TriggerLog struct {
	ID string `json:"id"`
	// TenantID 不对外（日志按租户查询，返回体里不需要它）。
	TenantID    string `json:"-"`
	SourceKind  string `json:"source_kind"`
	SourceID    string `json:"source_id"`
	EmployeeID  string `json:"employee_id,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Status      string `json:"status"`
	RunID       string `json:"run_id,omitempty"`
	Reason      string `json:"reason,omitempty"`
	TriggeredAt string `json:"triggered_at"`
}

// LogTrigger 写一条触发日志（成功/失败都要写：否则「今天没跑」与「跑了没记」无法区分）。
func (st *Store) LogTrigger(ctx context.Context, l *TriggerLog) error {
	if l.ID == "" {
		l.ID = idgen.New()
	}
	_, err := st.Pool.Exec(ctx, `
INSERT INTO trg.trigger_log (id,tenant_id,source_kind,source_id,employee_id,fingerprint,status,run_id,reason)
VALUES ($1,$2::uuid,$3,$4::uuid,NULLIF($5,'')::uuid,$6,$7,NULLIF($8,'')::uuid,$9)`,
		l.ID, l.TenantID, l.SourceKind, l.SourceID, l.EmployeeID, l.Fingerprint, l.Status, l.RunID, l.Reason)
	return err
}

// ListTriggerLogs 返回触发历史（可按 source_id 过滤）。
func (st *Store) ListTriggerLogs(ctx context.Context, tenantID, sourceID string, limit int) ([]TriggerLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := st.Pool.Query(ctx, `
SELECT id::text,source_kind,source_id::text,COALESCE(employee_id::text,''),fingerprint,status,
       COALESCE(run_id::text,''),reason,to_char(triggered_at,'YYYY-MM-DD"T"HH24:MI:SSOF')
FROM trg.trigger_log WHERE tenant_id=$1::uuid AND ($2='' OR source_id::text=$2)
ORDER BY triggered_at DESC LIMIT $3`, tenantID, sourceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TriggerLog, 0, 16)
	for rows.Next() {
		var l TriggerLog
		if err := rows.Scan(&l.ID, &l.SourceKind, &l.SourceID, &l.EmployeeID, &l.Fingerprint,
			&l.Status, &l.RunID, &l.Reason, &l.TriggeredAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }
