// 分组字典（cp.team）的 pgx 实现。与成员归属 `cp.member.team_name` 冗余并存，
// 所有改名/迁移都在同一事务内级联，避免出现「字典有组、成员悬空」。
package pg

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"staffbot/services/control-plane/domain"
)

const teamCols = `SELECT t.id,t.tenant_id,t.name,t.description,
COALESCE(t.leader_id::text,''),COALESCE(lm.display_name,''),
(SELECT count(*) FROM cp.member m WHERE m.tenant_id=t.tenant_id AND m.team_name=t.name) AS member_count
FROM cp.team t LEFT JOIN cp.member lm ON lm.id=t.leader_id`

func scanTeam(row pgx.Row) (*domain.Team, error) {
	var t domain.Team
	if err := row.Scan(&t.ID, &t.TenantID, &t.Name, &t.Description, &t.LeaderID, &t.LeaderName, &t.MemberCount); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return &t, nil
}

// CountTenants 统计租户数：公开注册页的团队下拉靠它判断能否安全展示（单租户才展示）。
func (s *Store) CountTenants(ctx context.Context) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM cp.tenant`).Scan(&n)
	return n, err
}

func (s *Store) ListTeams(ctx context.Context, tenantID string) ([]domain.Team, error) {
	rows, err := s.Pool.Query(ctx, teamCols+` WHERE t.tenant_id=$1 ORDER BY member_count DESC, t.name`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Team{}
	for rows.Next() {
		t, err := scanTeam(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

func (s *Store) TeamByName(ctx context.Context, tenantID, name string) (*domain.Team, error) {
	return scanTeam(s.Pool.QueryRow(ctx, teamCols+` WHERE t.tenant_id=$1 AND t.name=$2`, tenantID, name))
}

func (s *Store) CreateTeam(ctx context.Context, t *domain.Team) error {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO cp.team (id,tenant_id,name,description,leader_id)
VALUES ($1,$2,$3,$4,NULLIF($5,'')::uuid) ON CONFLICT (tenant_id,name) DO NOTHING`,
		t.ID, t.TenantID, t.Name, t.Description, t.LeaderID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrConflict
	}
	return nil
}

// UpdateTeam 只改描述/负责人；改名走 RenameTeamCascade（需要级联成员）。
func (s *Store) UpdateTeam(ctx context.Context, t *domain.Team) (string, error) {
	var oldName string
	err := s.Pool.QueryRow(ctx, `UPDATE cp.team
SET description=$3, leader_id=NULLIF($4,'')::uuid, updated_at=now()
WHERE tenant_id=$1 AND id=$2 RETURNING name`, t.TenantID, t.ID, t.Description, t.LeaderID).Scan(&oldName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return oldName, err
}

func (s *Store) RenameTeamCascade(ctx context.Context, tenantID, oldName, newName string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE cp.team SET name=$3, updated_at=now()
WHERE tenant_id=$1 AND name=$2`, tenantID, oldName, newName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	if _, err := tx.Exec(ctx, `UPDATE cp.member SET team_name=$3, updated_at=now()
WHERE tenant_id=$1 AND team_name=$2`, tenantID, oldName, newName); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteTeam 把「能不能删」与「真删」收在**同一个事务**里。
//
// 只靠调用方先 Count 再 Delete 有一条漏网：并发把成员移进来 →
// 会**静默**留下指向已删团队的 team_name（成员归属悬空，成员页/知识 ACL 全错）。
//
// SELECT ... FOR UPDATE 会与改成员指针所需的 FOR KEY SHARE 冲突，
// 于是「检查时不成立、删除时成立」被堵死。
func (s *Store) DeleteTeam(ctx context.Context, tenantID, id string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM cp.team WHERE tenant_id=$1 AND id=$2 FOR UPDATE`,
		tenantID, id).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cp.member WHERE tenant_id=$1 AND team_name=$2)`,
		tenantID, name).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return domain.ErrConflict
	}
	if _, err := tx.Exec(ctx, `DELETE FROM cp.team WHERE tenant_id=$1 AND id=$2`, tenantID, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CountTeamMembers 按成员显式 team_name 统计（0007 已把动态继承写实，口径一致）。
func (s *Store) CountTeamMembers(ctx context.Context, tenantID, name string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM cp.member
WHERE tenant_id=$1 AND team_name=$2`, tenantID, strings.TrimSpace(name)).Scan(&n)
	return n, err
}

func (s *Store) MoveMembersToTeam(ctx context.Context, tenantID, from, to string) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.member SET team_name=$3, updated_at=now()
WHERE tenant_id=$1 AND team_name=$2`, tenantID, from, to)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ListTeamTree 按 path 排序返回全部部门节点（父一定排在子之前，前端可一次建树）。
