// IM 通知出口的 pgx 实现。
package pg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"staffbot/services/control-plane/domain"
)

const notifyCols = `SELECT id,tenant_id,channel_id,chat_id,chat_name,
on_approval_created,on_approval_decided,enabled,created_at FROM cp.im_notify_config`

func scanNotify(row pgx.Row) (*domain.IMNotifyConfig, error) {
	var c domain.IMNotifyConfig
	var created time.Time
	err := row.Scan(&c.ID, &c.TenantID, &c.ChannelID, &c.ChatID, &c.ChatName,
		&c.OnApprovalCreated, &c.OnApprovalDecided, &c.Enabled, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.CreatedAt = created.UTC().Format(time.RFC3339)
	return &c, nil
}

func (s *Store) ListNotifyConfigs(ctx context.Context, tenantID string) ([]domain.IMNotifyConfig, error) {
	rows, err := s.Pool.Query(ctx, notifyCols+` WHERE tenant_id=$1 ORDER BY created_at`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.IMNotifyConfig{}
	for rows.Next() {
		c, err := scanNotify(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (s *Store) UpsertNotifyConfig(ctx context.Context, c *domain.IMNotifyConfig) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO cp.im_notify_config
(id,tenant_id,channel_id,chat_id,chat_name,on_approval_created,on_approval_decided,enabled,created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT (tenant_id,channel_id,chat_id) DO UPDATE SET
  chat_name=EXCLUDED.chat_name, on_approval_created=EXCLUDED.on_approval_created,
  on_approval_decided=EXCLUDED.on_approval_decided, enabled=EXCLUDED.enabled, updated_at=now()`,
		c.ID, c.TenantID, c.ChannelID, c.ChatID, c.ChatName,
		c.OnApprovalCreated, c.OnApprovalDecided, c.Enabled, nil)
	return err
}

func (s *Store) DeleteNotifyConfig(ctx context.Context, tenantID, id string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM cp.im_notify_config WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}
