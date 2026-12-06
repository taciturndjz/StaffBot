package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"staffbot/kit/idgen"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// ListSkills 只返回轻量字段（name/description/version），按 names 白名单过滤；跨租户天然隔离。
func (s *Store) ListSkills(ctx context.Context, tenantID string, names []string) ([]ports.Skill, error) {
	rows, err := s.Pool.Query(ctx, `
SELECT name, description, version FROM cap.skill
-- COALESCE 是必须的：names 为空时 pgx 把 nil slice 传成 NULL，
-- 而 cardinality(NULL)=NULL、NULL=0 还是 NULL → 整条 WHERE 变成 NULL，一行都查不出来。
WHERE tenant_id=$1 AND (COALESCE(cardinality($2::text[]), 0) = 0 OR name = ANY($2::text[]))
ORDER BY name`, tenantID, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.Skill
	for rows.Next() {
		var sk ports.Skill
		if err := rows.Scan(&sk.Name, &sk.Description, &sk.Version); err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, rows.Err()
}

// GetSkill 取正文；跨租户或不存在一律 domain.ErrNotFound（不泄露存在性）。
func (s *Store) GetSkill(ctx context.Context, tenantID, name string) (*ports.Skill, error) {
	var sk ports.Skill
	err := s.Pool.QueryRow(ctx, `
SELECT name, description, version, body_md FROM cap.skill WHERE tenant_id=$1 AND name=$2`,
		tenantID, name).Scan(&sk.Name, &sk.Description, &sk.Version, &sk.Body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sk, nil
}

// GetSkillTenant 只为跨租户 404 语义服务：查不到就返回 domain.ErrNotFound。

// UpsertSkill 是唯一写入点（cp 经由 gRPC 调到这里，绝不直连表）。
func (s *Store) UpsertSkill(ctx context.Context, sk *ports.Skill) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO cap.skill (id, tenant_id, name, version, description, body_md, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (tenant_id, name) DO UPDATE
SET version = EXCLUDED.version, description = EXCLUDED.description,
    body_md = EXCLUDED.body_md, updated_at = now()`,
		idgen.New(), sk.TenantID, sk.Name, sk.Version, sk.Description, sk.Body, sk.CreatedBy)
	return err
}

func (s *Store) DeleteSkill(ctx context.Context, tenantID, name string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM cap.skill WHERE tenant_id=$1 AND name=$2`, tenantID, name)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// 编译期断言：Store 满足 SkillStore（cap.* 单 owner，不靠约定）。
var _ ports.SkillStore = (*Store)(nil)
