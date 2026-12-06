// Package pg 是 im-gateway 的 pgx 适配器。
package pg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/kit/idgen"
	"staffbot/services/im-gateway/domain"
)

type Store struct{ Pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

func newWebhookID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return idgen.New()[:32]
	}
	return hex.EncodeToString(b)
}

const channelCols = `SELECT id::text,tenant_id::text,provider,provider_tenant_id,webhook_id,credentials_enc,status,updated_at FROM im.channel`

func scanChannel(row pgx.Row) (*domain.Channel, error) {
	var c domain.Channel
	var updated time.Time
	if err := row.Scan(&c.ID, &c.TenantID, &c.Provider, &c.ProviderTenantID, &c.WebhookID, &c.CredentialsJSON, &c.Status, &updated); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	c.UpdatedAt = updated.UTC().Format(time.RFC3339)
	return &c, nil
}

func (s *Store) UpsertChannel(ctx context.Context, ch *domain.Channel) error {
	if ch.ID == "" {
		ch.ID = idgen.New()
	}
	if ch.WebhookID == "" {
		ch.WebhookID = newWebhookID()
	}
	if ch.Status == "" {
		ch.Status = "active"
	}
	if ch.ProviderTenantID == "" {
		ch.ProviderTenantID = ch.Provider + "-default"
	}
	err := s.Pool.QueryRow(ctx, `
INSERT INTO im.channel (id,tenant_id,provider,provider_tenant_id,credentials_enc,webhook_id,status)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (tenant_id,provider,provider_tenant_id) DO UPDATE SET
  status=EXCLUDED.status,
  credentials_enc=CASE WHEN length(EXCLUDED.credentials_enc)>0 THEN EXCLUDED.credentials_enc ELSE im.channel.credentials_enc END,
  updated_at=now()
RETURNING id::text`,
		ch.ID, ch.TenantID, ch.Provider, ch.ProviderTenantID, ch.CredentialsJSON, ch.WebhookID, ch.Status).Scan(&ch.ID)
	return err
}

func (s *Store) GetChannelByWebhookID(ctx context.Context, webhookID string) (*domain.Channel, error) {
	return scanChannel(s.Pool.QueryRow(ctx, channelCols+` WHERE webhook_id=$1`, webhookID))
}

func (s *Store) GetChannel(ctx context.Context, id string) (*domain.Channel, error) {
	return scanChannel(s.Pool.QueryRow(ctx, channelCols+` WHERE id=$1`, id))
}

func (s *Store) ListChannels(ctx context.Context, tenantID string) ([]domain.Channel, error) {
	rows, err := s.Pool.Query(ctx, channelCols+` WHERE tenant_id=$1 ORDER BY provider,created_at`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (s *Store) SetChannelStatus(ctx context.Context, tenantID, id, status string) (*domain.Channel, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE im.channel SET status=$3, updated_at=now() WHERE tenant_id=$1 AND id=$2`, tenantID, id, status)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, domain.ErrNotFound
	}
	return s.GetChannel(ctx, id)
}

// DeleteChannel 单事务清掉渠道与全部派生数据（先子表后主表，绕开 FK）。
func (s *Store) DeleteChannel(ctx context.Context, tenantID, id string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{
		`DELETE FROM im.run_route WHERE tenant_id=$1 AND channel_id=$2`,
		`DELETE FROM im.binding WHERE tenant_id=$1 AND channel_id=$2`,
		`DELETE FROM im.chat_session WHERE tenant_id=$1 AND channel_id=$2`,
	} {
		if _, err := tx.Exec(ctx, q, tenantID, id); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`DELETE FROM im.message_ref WHERE channel_id=$1`,
		`DELETE FROM im.dedup WHERE channel_id=$1`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM im.channel WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return tx.Commit(ctx)
}

func (s *Store) MarkDedup(ctx context.Context, channelID, eventID string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO im.dedup (channel_id,provider_event_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, channelID, eventID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) BindMember(ctx context.Context, tenantID, channelID, providerUserID, memberID, displayName string) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO im.binding (id,tenant_id,channel_id,provider_user_id,member_id,display_name,synced_at)
VALUES (gen_random_uuid(),$1,$2,$3,NULLIF($4,'')::uuid,$5,now())
ON CONFLICT (channel_id,provider_user_id) DO UPDATE SET member_id=EXCLUDED.member_id, display_name=EXCLUDED.display_name, synced_at=now()`,
		tenantID, channelID, providerUserID, memberID, displayName)
	return err
}

func (s *Store) MemberByProvider(ctx context.Context, channelID, providerUserID string) (*domain.Binding, error) {
	var b domain.Binding
	err := s.Pool.QueryRow(ctx, `SELECT member_id::text FROM im.binding WHERE channel_id=$1 AND provider_user_id=$2 AND revoked_at IS NULL`, channelID, providerUserID).
		Scan(&b.MemberID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) UpsertChatSession(ctx context.Context, tenantID, channelID, chatID, threadID, employeeID string) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `
INSERT INTO im.chat_session (id,tenant_id,channel_id,chat_id,thread_id,employee_id)
VALUES (gen_random_uuid(),$1,$2,$3,$4,NULLIF($5,'')::uuid)
ON CONFLICT (channel_id,chat_id,thread_id) DO UPDATE SET updated_at=now()
RETURNING id::text`, tenantID, channelID, chatID, threadID, employeeID).Scan(&id)
	return id, err
}

func (s *Store) SaveMessageRef(ctx context.Context, ref domain.MessageRef) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO im.message_ref (id,channel_id,chat_id,thread_id,provider_message_id,run_id,kind)
VALUES (gen_random_uuid(),$1,$2,$3,$4,NULLIF($5,'')::uuid,$6)
ON CONFLICT (channel_id,provider_message_id) DO NOTHING`,
		ref.ChannelID, ref.ChatID, ref.ThreadID, ref.ProviderMessageID, ref.RunID, ref.Kind)
	return err
}

// SaveRunRoute 落 run → 渠道上下文映射（幂等：同一 run 重放不覆盖）。
func (s *Store) SaveRunRoute(ctx context.Context, r *domain.RunRoute) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO im.run_route (run_id,tenant_id,channel_id,provider,chat_id,thread_id,provider_event_id,member_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,'')::uuid) ON CONFLICT (run_id) DO NOTHING`,
		r.RunID, r.TenantID, r.ChannelID, r.Provider, r.ChatID, r.ThreadID, r.ProviderEventID, r.MemberID)
	return err
}

// LatestRunIDByChat 返回该会话最近一次 run（`/steer` 找「当前任务」用）。
// member_id 过滤保证群聊里 A 不能给 B 的任务插话（跨成员由 runtime 再兜一次）。
func (s *Store) LatestRunIDByChat(ctx context.Context, tenantID, chatID, memberID string) (string, error) {
	var id string
	q := `SELECT run_id::text FROM im.run_route WHERE tenant_id=$1 AND chat_id=$2`
	args := []any{tenantID, chatID}
	if memberID != "" {
		q += ` AND member_id=$3`
		args = append(args, memberID)
	}
	err := s.Pool.QueryRow(ctx, q+` ORDER BY created_at DESC LIMIT 1`, args...).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// GetRunRoute 查不到返回 (nil, nil)：控制台试跑等非 IM 来源 run 不投递。
func (s *Store) GetRunRoute(ctx context.Context, runID string) (*domain.RunRoute, error) {
	var r domain.RunRoute
	err := s.Pool.QueryRow(ctx, `
SELECT run_id,tenant_id,channel_id,provider,chat_id,thread_id,provider_event_id,COALESCE(member_id::text,''),restricted
FROM im.run_route WHERE run_id=$1`, runID).
		Scan(&r.RunID, &r.TenantID, &r.ChannelID, &r.Provider, &r.ChatID, &r.ThreadID, &r.ProviderEventID, &r.MemberID, &r.Restricted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// MarkRunRestricted 标记本次运行命中受限资料：后续正文不再进群（幂等）。
func (s *Store) MarkRunRestricted(ctx context.Context, runID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE im.run_route SET restricted=true WHERE run_id=$1`, runID)
	return err
}

// IsDelivered 只读判重（消费入口用）：投递成功后才写 dedup，因此崩溃重投能看到 false。
func (s *Store) IsDelivered(ctx context.Context, runID string, seq int64) (bool, error) {
	var exists bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM im.delivery_dedup WHERE run_id=$1 AND seq=$2)`,
		runID, seq).Scan(&exists)
	return exists, err
}

// MarkDelivered 用主键冲突做消费幂等：返回 true 表示首次投递。
func (s *Store) MarkDelivered(ctx context.Context, runID string, seq int64) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO im.delivery_dedup (run_id,seq) VALUES ($1,$2) ON CONFLICT DO NOTHING`, runID, seq)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// MemberByID 按成员反查 provider_user_id（通知定向发送用）。
func (s *Store) MemberByID(ctx context.Context, tenantID, channelID, memberID string) (*domain.Binding, error) {
	var b domain.Binding
	err := s.Pool.QueryRow(ctx, `SELECT member_id, provider_user_id, channel_id, COALESCE(display_name,'')
FROM im.binding WHERE tenant_id=$1 AND channel_id=$2 AND member_id=$3 AND revoked_at IS NULL
ORDER BY updated_at DESC LIMIT 1`, tenantID, channelID, memberID).
		Scan(&b.MemberID, &b.ProviderUserID, &b.ChannelID, &b.DisplayName)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return &b, nil
}

// AnyBindingByMember 跨渠道取该成员最近一条有效绑定（优先仍 active 的渠道）。
func (s *Store) AnyBindingByMember(ctx context.Context, tenantID, memberID string) (*domain.Binding, error) {
	var b domain.Binding
	err := s.Pool.QueryRow(ctx, `SELECT b.member_id, b.provider_user_id, b.channel_id, COALESCE(b.display_name,'')
FROM im.binding b JOIN im.channel c ON c.id=b.channel_id
WHERE b.tenant_id=$1 AND b.member_id=$2 AND b.revoked_at IS NULL AND c.status='active'
ORDER BY b.updated_at DESC LIMIT 1`, tenantID, memberID).
		Scan(&b.MemberID, &b.ProviderUserID, &b.ChannelID, &b.DisplayName)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return &b, nil
}

// BoundMembers 批量返回「已绑定且渠道 active」的成员 ID（未绑定的不会出现在结果里）。
func (s *Store) BoundMembers(ctx context.Context, tenantID string, memberIDs []string) ([]string, error) {
	if len(memberIDs) == 0 {
		return nil, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT b.member_id::text
FROM im.binding b JOIN im.channel c ON c.id=b.channel_id
WHERE b.tenant_id=$1 AND b.member_id = ANY($2::uuid[]) AND b.revoked_at IS NULL AND c.status='active'`,
		tenantID, memberIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) ListChatGroups(ctx context.Context, tenantID, channelID string) ([]domain.ChatGroup, error) {
	rows, err := s.Pool.Query(ctx, `SELECT g.id,g.tenant_id,g.channel_id,g.chat_id,g.name,g.require_mention,
COALESCE(b.team_name,''),to_char(g.created_at,'YYYY-MM-DD"T"HH24:MI:SSOF')
FROM im.chat_group g
LEFT JOIN im.group_dept_binding b
  ON b.tenant_id=g.tenant_id AND b.channel_id=g.channel_id AND b.chat_id=g.chat_id
WHERE g.tenant_id=$1 AND ($2='' OR g.channel_id::text=$2) ORDER BY g.created_at`, tenantID, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.ChatGroup{}
	for rows.Next() {
		var g domain.ChatGroup
		if err := rows.Scan(&g.ID, &g.TenantID, &g.ChannelID, &g.ChatID, &g.Name, &g.RequireMention,
			&g.TeamName, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) UpsertChatGroup(ctx context.Context, g *domain.ChatGroup) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO im.chat_group (id,tenant_id,channel_id,chat_id,name,require_mention)
VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (channel_id, chat_id) DO UPDATE SET name=EXCLUDED.name, require_mention=EXCLUDED.require_mention`,
		g.ID, g.TenantID, g.ChannelID, g.ChatID, g.Name, g.RequireMention)
	return err
}

func (s *Store) DeleteChatGroup(ctx context.Context, tenantID, id string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM im.chat_group WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// GroupTeam 返回该群绑定的部门（空=未绑定）。查不到也返回空，不报错：
// 「未绑定」是正常状态（回退提问人团队），不该让入站消息失败。
func (s *Store) GroupTeam(ctx context.Context, tenantID, channelID, chatID string) (string, error) {
	var team string
	err := s.Pool.QueryRow(ctx, `
SELECT team_name FROM im.group_dept_binding
WHERE tenant_id=$1 AND channel_id=$2::uuid AND chat_id=$3`, tenantID, channelID, chatID).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return team, err
}

// BindGroupTeam 绑定/解绑群的归属部门。team="" 表示解绑（删行，不留空值行）。
func (s *Store) BindGroupTeam(ctx context.Context, tenantID, channelID, chatID, team, actorID string) error {
	if strings.TrimSpace(team) == "" {
		_, err := s.Pool.Exec(ctx, `DELETE FROM im.group_dept_binding
WHERE tenant_id=$1 AND channel_id=$2::uuid AND chat_id=$3`, tenantID, channelID, chatID)
		return err
	}
	_, err := s.Pool.Exec(ctx, `
INSERT INTO im.group_dept_binding (id,tenant_id,channel_id,chat_id,team_name,updated_by)
VALUES ($1,$2,$3::uuid,$4,$5,NULLIF($6,'')::uuid)
ON CONFLICT (tenant_id, channel_id, chat_id) DO UPDATE
  SET team_name=EXCLUDED.team_name, updated_by=EXCLUDED.updated_by, updated_at=now()`,
		idgen.New(), tenantID, channelID, chatID, team, actorID)
	return err
}
