// Package pg 是 cap.* 的持久化适配器（只操作自己的 schema，AGENTS §5.2）。
package pg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/services/capability-hub/ports"
)

// Store 实现 ports.Store。
type Store struct{ Pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

// UpsertSession 是「同一 workspace 只有一行」的唯一写入点。
// container_id 变化（容器重建）时覆盖，状态与错误也一并刷新。
func (s *Store) UpsertSession(ctx context.Context, w *ports.Session) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO cap.workspace_session (id, tenant_id, workspace_id, container_id, status, last_error, last_active_at)
VALUES ($1,$2,$3,$4,$5,$6,now())
ON CONFLICT (tenant_id, workspace_id) DO UPDATE
SET container_id = EXCLUDED.container_id,
    status = EXCLUDED.status,
    last_error = EXCLUDED.last_error,
    last_active_at = now()`,
		w.ID, w.TenantID, w.WorkspaceID, w.ContainerID, w.Status, w.LastError)
	return err
}

func (s *Store) GetSession(ctx context.Context, tenantID, workspaceID string) (*ports.Session, error) {
	var w ports.Session
	err := s.Pool.QueryRow(ctx, `
SELECT id, tenant_id, workspace_id, container_id, status, last_error, last_active_at, created_at
FROM cap.workspace_session WHERE tenant_id=$1 AND workspace_id=$2`, tenantID, workspaceID).
		Scan(&w.ID, &w.TenantID, &w.WorkspaceID, &w.ContainerID, &w.Status, &w.LastError, &w.LastActiveAt, &w.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &w, nil
}

// MarkActive 每次工具调用刷新活跃时间（Reaper 据此判断闲置）。
func (s *Store) MarkActive(ctx context.Context, tenantID, workspaceID string) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE cap.workspace_session SET last_active_at=now() WHERE tenant_id=$1 AND workspace_id=$2`,
		tenantID, workspaceID)
	return err
}

// MarkStopped 只改状态与原因，**不碰 last_active_at**：
// 回收动作本身不是「活动」，刷掉时间会让 retention 计时重新开始（卷就永远删不掉）。
func (s *Store) MarkStopped(ctx context.Context, w *ports.Session) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE cap.workspace_session SET status=$3, last_error=$4 WHERE tenant_id=$1 AND workspace_id=$2`,
		w.TenantID, w.WorkspaceID, w.Status, w.LastError)
	return err
}

func (s *Store) SessionsByStatus(ctx context.Context, status string, before time.Time, limit int) ([]ports.Session, error) {
	rows, err := s.Pool.Query(ctx, `
SELECT id, tenant_id, workspace_id, container_id, status, last_error, last_active_at, created_at
FROM cap.workspace_session
WHERE status=$1 AND last_active_at < $2
ORDER BY last_active_at ASC LIMIT $3`, status, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.Session
	for rows.Next() {
		var w ports.Session
		if err := rows.Scan(&w.ID, &w.TenantID, &w.WorkspaceID, &w.ContainerID, &w.Status,
			&w.LastError, &w.LastActiveAt, &w.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// AppendAudit 每次工具调用写一行（只存 args_hash，不存明文参数）。
func (s *Store) AppendAudit(ctx context.Context, a *ports.Audit) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO cap.tool_audit
 (id, tenant_id, run_id, workspace_id, tool_name, args_hash, subject_id, decision, error_kind, duration_ms, artifact_ref, degraded)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		a.ID, a.TenantID, a.RunID, a.WorkspaceID, a.ToolName, a.ArgsHash, a.SubjectID,
		a.Decision, a.ErrorKind, a.DurationMS, a.ArtifactRef, a.Degraded)
	return err
}
