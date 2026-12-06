// Package pg 是 control-plane 的 pgx 适配器。
package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

type Store struct{ Pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// jsonArg 同上：jsonb 参数一律用 text 传，避免 []byte 被当成 bytea。
func mapArg(m map[string]bool) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// uuidOrNew：调用方没给 id 时生成一个（UUIDv7，可排序）。
func uuidOrNew(id string) string {
	if id != "" {
		return id
	}
	return idgen.New()
}

func jsonArg(b []byte) string {
	if len(b) == 0 || !json.Valid(b) {
		return "{}"
	}
	return string(b)
}

// ---------- members ----------

const memberCols = `SELECT m.id,m.tenant_id,COALESCE(m.email,''),m.display_name,m.perm_epoch,m.status,m.dept_ids,m.acl_subjects,
COALESCE(m.password_hash,''),COALESCE(m.manager_id::text,''),COALESCE(max(mgr.display_name),''),
COALESCE(m.avatar_url,''),
COALESCE(NULLIF(m.team_name,''),COALESCE(max(mgr.team_name),''),''),
COALESCE(array_agg(r.name) FILTER (WHERE r.name IS NOT NULL),'{}')
FROM cp.member m
LEFT JOIN cp.member mgr ON mgr.id = m.manager_id
LEFT JOIN cp.member_role mr ON mr.tenant_id=m.tenant_id AND mr.member_id=m.id
LEFT JOIN cp.role r ON r.id=mr.role_id`

func (s *Store) scanMember(row pgx.Row) (*domain.Member, error) {
	var m domain.Member
	if err := row.Scan(&m.ID, &m.TenantID, &m.Email, &m.DisplayName, &m.PermEpoch, &m.Status, &m.DeptIDs, &m.ACLSubjects,
		&m.PasswordHash, &m.ManagerID, &m.ManagerName, &m.AvatarURL, &m.TeamName,
		&m.Roles); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return &m, nil
}

func (s *Store) MemberByEmail(ctx context.Context, tenantID, email string) (*domain.Member, error) {
	return s.scanMember(s.Pool.QueryRow(ctx, memberCols+` WHERE m.tenant_id=$1 AND m.email=$2 GROUP BY m.id`, tenantID, email))
}

func (s *Store) MemberByID(ctx context.Context, tenantID, id string) (*domain.Member, error) {
	return s.scanMember(s.Pool.QueryRow(ctx, memberCols+` WHERE m.tenant_id=$1 AND m.id=$2 GROUP BY m.id`, tenantID, id))
}

// ListMembersPage 按 id 升序分页（uuidv7 可排序）：成员过千时列表页不再一次拉全量。
// afterID 为空表示第一页；返回的切片若满 limit 条，调用方据此给 next cursor。
func (s *Store) ListMembersPage(ctx context.Context, tenantID, afterID string, limit int) ([]domain.Member, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.Pool.Query(ctx, memberCols+` WHERE m.tenant_id=$1 AND ($2='' OR m.id > $2::uuid)
 GROUP BY m.id ORDER BY m.id LIMIT $3`, tenantID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Member, 0, limit)
	for rows.Next() {
		m, err := s.scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// MemberTeamMap 只取 id → team_name（知识可见范围判定用；不要为了一列团队名拉整行成员）。
func (s *Store) MemberTeamMap(ctx context.Context, tenantID string) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text, COALESCE(team_name,'') FROM cp.member WHERE tenant_id=$1`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, team string
		if err := rows.Scan(&id, &team); err != nil {
			return nil, err
		}
		out[id] = team
	}
	return out, rows.Err()
}

func (s *Store) ListMembers(ctx context.Context, tenantID string) ([]domain.Member, error) {
	rows, err := s.Pool.Query(ctx, memberCols+` WHERE m.tenant_id=$1 GROUP BY m.id ORDER BY m.created_at`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Member
	for rows.Next() {
		m, err := s.scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (s *Store) MemberRoleNames(ctx context.Context, tenantID, memberID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.name FROM cp.member_role mr JOIN cp.role r ON r.id=mr.role_id WHERE mr.tenant_id=$1 AND mr.member_id=$2`, tenantID, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// CreateMember 单事务写入成员与其角色；邮箱唯一冲突映射为 domain.ErrConflict。
func (s *Store) CreateMember(ctx context.Context, m *domain.Member, roleNames []string, grantedBy string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
INSERT INTO cp.member (id,tenant_id,email,display_name,dept_ids,acl_subjects,perm_epoch,status,password_hash,manager_id,avatar_url,team_name)
VALUES ($1,$2,$3,$4,COALESCE($5,'{}'::text[]),COALESCE($6,'{}'::text[]),$7,$8,$9,NULLIF($10,'')::uuid,$11,$12)
ON CONFLICT (tenant_id,email) DO NOTHING`,
		// dept_ids / acl_subjects 是 NOT NULL 数组：nil 切片会被编码成 NULL，必须 COALESCE。
		m.ID, m.TenantID, m.Email, m.DisplayName, m.DeptIDs, m.ACLSubjects, 1, m.Status, m.PasswordHash, m.ManagerID, m.AvatarURL, m.TeamName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrConflict
	}
	for _, role := range domain.NormalizeRoles(roleNames) {
		rt, err := tx.Exec(ctx, `INSERT INTO cp.member_role (tenant_id,member_id,role_id,granted_by)
SELECT $1,$2,id,NULLIF($4,'')::uuid FROM cp.role WHERE tenant_id=$1 AND name=$3 ON CONFLICT DO NOTHING`,
			m.TenantID, m.ID, role, grantedBy)
		if err != nil {
			return err
		}
		if rt.RowsAffected() == 0 {
			return fmt.Errorf("角色不存在: %s", role)
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) UpdateMemberPassword(ctx context.Context, tenantID, memberID, passwordHash string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.member SET password_hash=$3, updated_at=now() WHERE tenant_id=$1 AND id=$2`,
		tenantID, memberID, passwordHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Store) UpdateMemberProfile(ctx context.Context, tenantID, memberID, displayName, avatarURL, teamName string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.member
SET display_name=COALESCE(NULLIF($3,''),display_name), avatar_url=$4,
    team_name=COALESCE(NULLIF($5,''),team_name), updated_at=now()
WHERE tenant_id=$1 AND id=$2`, tenantID, memberID, displayName, avatarURL, teamName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Store) UpdateMemberStatus(ctx context.Context, tenantID, memberID, status string) (int64, error) {
	var epoch int64
	err := s.Pool.QueryRow(ctx, `UPDATE cp.member SET status=$3, perm_epoch=perm_epoch+1, updated_at=now()
WHERE tenant_id=$1 AND id=$2 RETURNING perm_epoch`, tenantID, memberID, status).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrNotFound
	}
	return epoch, err
}

func (s *Store) CountActiveEnterpriseAdmins(ctx context.Context, tenantID string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `
SELECT count(DISTINCT m.id) FROM cp.member m
JOIN cp.member_role mr ON mr.tenant_id=m.tenant_id AND mr.member_id=m.id
JOIN cp.role r ON r.id=mr.role_id
WHERE m.tenant_id=$1 AND m.status='active' AND r.name=$2`, tenantID, domain.RoleEnterpriseAdmin).Scan(&n)
	return n, err
}

func (s *Store) UpdateMemberManager(ctx context.Context, tenantID, memberID, managerID string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.member SET manager_id=NULLIF($3,'')::uuid, updated_at=now()
WHERE tenant_id=$1 AND id=$2`, tenantID, memberID, managerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Store) UpdateMemberTeam(ctx context.Context, tenantID, memberID, teamName string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.member m
SET team_name=$3, updated_at=now()
WHERE m.tenant_id=$1 AND m.id=$2`, tenantID, memberID, teamName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// EscalatePendingApprovals 把某位审批人名下的 pending 待办回流企业管理员池（单步审批：只改主单）。
func (s *Store) EscalatePendingApprovals(ctx context.Context, tenantID, fromAssigneeID string) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.approval_request
SET assignee_id=NULL, version=version+1, updated_at=now()
WHERE tenant_id=$1 AND assignee_id=$2 AND status='pending'`, tenantID, fromAssigneeID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *Store) SetMemberRoles(ctx context.Context, tenantID, memberID string, roles []string, grantedBy string) (int64, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM cp.member_role WHERE tenant_id=$1 AND member_id=$2`, tenantID, memberID); err != nil {
		return 0, err
	}
	for _, role := range domain.NormalizeRoles(roles) {
		tag, err := tx.Exec(ctx, `INSERT INTO cp.member_role (tenant_id,member_id,role_id,granted_by)
SELECT $1,$2,id,NULLIF($4,'')::uuid FROM cp.role WHERE tenant_id=$1 AND name=$3`, tenantID, memberID, role, grantedBy)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() == 0 {
			return 0, fmt.Errorf("角色不存在: %s", role)
		}
	}
	var epoch int64
	// 角色切换只递增一次 epoch（返回值即 DB 真值）。
	if err := tx.QueryRow(ctx, `UPDATE cp.member
SET perm_epoch=perm_epoch+1, updated_at=now()
WHERE tenant_id=$1 AND id=$2 RETURNING perm_epoch`, tenantID, memberID).Scan(&epoch); err != nil {
		return 0, err
	}
	return epoch, tx.Commit(ctx)
}

func (s *Store) BumpMemberEpochs(ctx context.Context, tenantID string, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	_, err := s.Pool.Exec(ctx, `UPDATE cp.member SET perm_epoch=perm_epoch+1, updated_at=now()
WHERE tenant_id=$1 AND id = ANY($2::uuid[])`, tenantID, memberIDs)
	return err
}

// ---------- employees ----------

// EmployeeNameTaken 判断该成员名下是否已有同名（slug）Agent。
func (s *Store) EmployeeNameTaken(ctx context.Context, tenantID, ownerID, name string) (bool, error) {
	var exists bool
	err := s.Pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM cp.employee WHERE tenant_id=$1::uuid AND owner_id=$2::uuid AND name=$3)`,
		tenantID, ownerID, name).Scan(&exists)
	return exists, err
}

const employeeCols = `SELECT e.id,e.tenant_id,e.name,e.display_name,e.mode,e.owner_id,e.visibility_scope,e.status,
COALESCE(e.current_version_id::text,''),COALESCE(e.basic_config,'{}'),COALESCE(e.draft_dsl,'null'),COALESCE(e.draft_dsl_hash,''),e.updated_at,
COALESCE(om.display_name,''),COALESCE(om.email,''),COALESCE(om.avatar_url,''),COALESCE(e.team_leader_id::text,''),
COALESCE(NULLIF(tl.team_name,''),NULLIF(om.team_name,''),COALESCE(mgr.team_name,''),''),e.created_at,
(SELECT count(*) FROM cp.channel_binding cb WHERE cb.employee_id=e.id),
(SELECT count(*) FROM cp.member_favorite f WHERE f.tenant_id=e.tenant_id AND f.employee_id=e.id)
FROM cp.employee e
LEFT JOIN cp.member om ON om.id=e.owner_id
LEFT JOIN cp.member tl ON tl.id=e.team_leader_id
LEFT JOIN cp.member mgr ON mgr.id=om.manager_id`

func (s *Store) scanEmployee(row pgx.Row) (*domain.Employee, error) {
	var e domain.Employee
	var updated, created time.Time
	if err := row.Scan(&e.ID, &e.TenantID, &e.Name, &e.DisplayName, &e.Mode, &e.OwnerID, &e.VisibilityScope, &e.Status,
		&e.CurrentVersionID, &e.BasicConfig, &e.DraftDSL, &e.DraftDSLHash, &updated,
		&e.OwnerName, &e.OwnerEmail, &e.OwnerAvatar, &e.TeamLeaderID, &e.TeamName, &created,
		&e.ChannelCount, &e.FavoriteCount); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	e.UpdatedAt, e.CreatedAt = ts(updated), ts(created)
	return &e, nil
}

func (s *Store) CreateEmployee(ctx context.Context, e *domain.Employee) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO cp.employee (id,tenant_id,name,display_name,mode,owner_id,visibility_scope,status,basic_config,draft_dsl,draft_dsl_hash)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,''))`,
		e.ID, e.TenantID, e.Name, e.DisplayName, e.Mode, e.OwnerID, e.VisibilityScope, e.Status, jsonArg(e.BasicConfig), jsonArg(e.DraftDSL), e.DraftDSLHash)
	return err
}

func (s *Store) GetEmployee(ctx context.Context, tenantID, id string) (*domain.Employee, error) {
	return s.scanEmployee(s.Pool.QueryRow(ctx, employeeCols+` WHERE e.tenant_id=$1 AND e.id=$2`, tenantID, id))
}

func (s *Store) ListEmployees(ctx context.Context, tenantID, memberID, mode string) ([]domain.Employee, error) {
	var rows pgx.Rows
	var err error
	if mode == "all" {
		rows, err = s.Pool.Query(ctx, employeeCols+` WHERE e.tenant_id=$1 ORDER BY e.updated_at DESC`, tenantID)
	} else {
		m, merr := s.MemberByID(ctx, tenantID, memberID)
		if merr != nil {
			return nil, merr
		}
		subjects := []string{"user:" + memberID, memberID}
		for _, d := range m.DeptIDs {
			subjects = append(subjects, d, "dept:"+d)
		}
		for _, r := range m.Roles {
			subjects = append(subjects, r, "role:"+r)
		}
		subjects = append(subjects, m.ACLSubjects...)
		publicCond := "e.visibility_scope='all' OR"
		if mode == "mine" {
			publicCond = ""
		}
		rows, err = s.Pool.Query(ctx, employeeCols+` WHERE e.tenant_id=$1 AND (
e.owner_id=$2 OR `+publicCond+` EXISTS (
  SELECT 1 FROM cp.resource_acl a WHERE a.tenant_id=$1 AND a.resource_type='employee' AND a.resource_id=e.id
  AND a.effect='allow' AND a.subject_id = ANY($3)))
ORDER BY e.updated_at DESC`, tenantID, memberID, subjects)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Employee
	for rows.Next() {
		e, err := s.scanEmployee(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func (s *Store) SaveEmployeeDraft(ctx context.Context, id, displayName, mode string, basic, dsl []byte, hash string) error {
	basicArg := ""
	if len(basic) > 0 && json.Valid(basic) {
		basicArg = string(basic)
	}
	dslArg := ""
	if len(dsl) > 0 && json.Valid(dsl) {
		dslArg = string(dsl)
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.employee
SET display_name=COALESCE(NULLIF($5,''),display_name),
    mode=COALESCE(NULLIF($6,''),mode),
    basic_config=CASE WHEN $2='' THEN basic_config ELSE $2::jsonb END,
    draft_dsl=CASE WHEN $3='' THEN draft_dsl ELSE $3::jsonb END,
    draft_dsl_hash=COALESCE(NULLIF($4,''),draft_dsl_hash),
    updated_at=now()
WHERE id=$1`, id, basicArg, dslArg, hash, displayName, mode)
	if err == nil && tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return err
}

func (s *Store) UpdateEmployeeStatus(ctx context.Context, id, from, to string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.employee SET status=$3, updated_at=now() WHERE id=$1 AND status=$2`, id, from, to)
	return tag.RowsAffected() == 1, err
}

func (s *Store) SetEmployeePublished(ctx context.Context, id, versionID string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.employee SET status='published', current_version_id=$2, updated_at=now() WHERE id=$1`, id, versionID)
	return tag.RowsAffected() == 1, err
}

func (s *Store) SetEmployeeVisibility(ctx context.Context, id, scope string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE cp.employee SET visibility_scope=$2, updated_at=now() WHERE id=$1`, id, scope)
	return err
}

func (s *Store) ReplaceACL(ctx context.Context, tenantID, resourceType, resourceID string, entries []domain.ACLEntry, grantedBy string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM cp.resource_acl WHERE tenant_id=$1 AND resource_type=$2 AND resource_id=$3`, tenantID, resourceType, resourceID); err != nil {
		return err
	}
	for _, e := range entries {
		effect := e.Effect
		if effect == "" {
			effect = "allow"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO cp.resource_acl (id,tenant_id,resource_type,resource_id,subject_type,subject_id,effect,permissions,granted_by)
VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,$6,$7,NULLIF($8,'')::uuid) ON CONFLICT DO NOTHING`,
			tenantID, resourceType, resourceID, e.SubjectType, e.SubjectID, effect, e.Permissions, grantedBy); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) ACL(ctx context.Context, tenantID, resourceType, resourceID string) ([]domain.ACLEntry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text,subject_type,subject_id,effect,permissions FROM cp.resource_acl WHERE tenant_id=$1 AND resource_type=$2 AND resource_id=$3`, tenantID, resourceType, resourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ACLEntry
	for rows.Next() {
		var e domain.ACLEntry
		if err := rows.Scan(&e.ID, &e.SubjectType, &e.SubjectID, &e.Effect, &e.Permissions); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- versions / bindings ----------

func (s *Store) CreateVersion(ctx context.Context, v *domain.Version) error {
	return s.Pool.QueryRow(ctx, `INSERT INTO cp.employee_version (id,employee_id,version,basic_config,dsl,dsl_hash,created_by)
VALUES ($1,$2,(SELECT COALESCE(MAX(version),0)+1 FROM cp.employee_version WHERE employee_id=$2),$3,$4,$5,$6) RETURNING version`,
		v.ID, v.EmployeeID, jsonArg(v.Basic), jsonArg(v.DSL), v.DSLHash, v.CreatedBy).Scan(&v.Version)
}

const versionCols = `SELECT id,employee_id,version,COALESCE(basic_config,'{}'),dsl,dsl_hash,COALESCE(created_by::text,''),created_at FROM cp.employee_version`

func (s *Store) scanVersion(row pgx.Row) (*domain.Version, error) {
	var v domain.Version
	var created time.Time
	if err := row.Scan(&v.ID, &v.EmployeeID, &v.Version, &v.Basic, &v.DSL, &v.DSLHash, &v.CreatedBy, &created); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	v.CreatedAt = ts(created)
	return &v, nil
}

func (s *Store) GetVersion(ctx context.Context, employeeID, versionID string) (*domain.Version, error) {
	if versionID == "" {
		return s.LatestVersion(ctx, employeeID)
	}
	return s.scanVersion(s.Pool.QueryRow(ctx, versionCols+` WHERE id=$1 AND employee_id=$2`, versionID, employeeID))
}

func (s *Store) LatestVersion(ctx context.Context, employeeID string) (*domain.Version, error) {
	return s.scanVersion(s.Pool.QueryRow(ctx, versionCols+` WHERE employee_id=$1 ORDER BY version DESC LIMIT 1`, employeeID))
}

func (s *Store) ReplaceBindings(ctx context.Context, employeeID string, channelIDs []string, rule []byte) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM cp.channel_binding WHERE employee_id=$1`, employeeID); err != nil {
		return err
	}
	for _, cid := range channelIDs {
		if _, err := tx.Exec(ctx, `INSERT INTO cp.channel_binding (id,employee_id,channel_id,trigger_rule)
VALUES (gen_random_uuid(),$1,NULLIF($2,'')::uuid,$3) ON CONFLICT DO NOTHING`, employeeID, cid, jsonArg(rule)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) Bindings(ctx context.Context, employeeID string) ([]domain.Binding, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text,employee_id::text,channel_id::text,trigger_rule FROM cp.channel_binding WHERE employee_id=$1`, employeeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Binding
	for rows.Next() {
		var b domain.Binding
		if err := rows.Scan(&b.ID, &b.EmployeeID, &b.ChannelID, &b.TriggerRule); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) EmployeeByChannel(ctx context.Context, tenantID, channelID string) (*domain.Employee, error) {
	return s.scanEmployee(s.Pool.QueryRow(ctx, employeeCols+` WHERE e.tenant_id=$1 AND e.id IN (
SELECT employee_id FROM cp.channel_binding WHERE channel_id=$2) LIMIT 1`, tenantID, channelID))
}

// DeleteEmployee 单事务清理派生数据后删除 Agent。
func (s *Store) DeleteEmployee(ctx context.Context, tenantID, id string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{
		`DELETE FROM cp.channel_binding WHERE employee_id=$1`,
		`DELETE FROM cp.resource_acl WHERE resource_type='employee' AND resource_id=$1`,
		`DELETE FROM cp.employee_version WHERE employee_id=$1`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
	}
	// 关联的待办审批统一作废，避免指向已删 Agent 的僵尸申请。
	if _, err := tx.Exec(ctx, `UPDATE cp.approval_request
SET status='cancelled', version=version+1, updated_at=now()
WHERE tenant_id=$1 AND target_type='employee' AND target_id=$2 AND status='pending'`, tenantID, id); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM cp.employee WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return tx.Commit(ctx)
}

// ---------- approvals / audit ----------

func (s *Store) CreateApproval(ctx context.Context, a *domain.Approval) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO cp.approval_request
(id,tenant_id,kind,applicant_id,target_type,target_id,payload,status,version,assignee_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,'pending',0,NULLIF($8,'')::uuid)`,
		a.ID, a.TenantID, a.Kind, a.ApplicantID, a.TargetType, a.TargetID, jsonArg(a.Payload), a.AssigneeID)
	if err != nil && strings.Contains(err.Error(), "23505") {
		// approval_request_pending_uniq：并发重复提交，交给上层翻 409。
		return domain.ErrConflict
	}
	return err
}

const approvalCols = `SELECT a.id,a.tenant_id,a.kind,a.applicant_id::text,COALESCE(m.display_name,''),COALESCE(m.avatar_url,''),a.target_type,a.target_id::text,
a.payload,a.status,a.version,COALESCE(a.reviewer_id::text,''),COALESCE(a.review_comment,''),a.created_at,a.reviewed_at,
COALESCE(a.assignee_id::text,''),COALESCE(asg.display_name,'')
FROM cp.approval_request a
LEFT JOIN cp.member m ON m.id=a.applicant_id
LEFT JOIN cp.member asg ON asg.id=a.assignee_id`

func scanApproval(row pgx.Row) (*domain.Approval, error) {
	var a domain.Approval
	var created time.Time
	var reviewed *time.Time
	if err := row.Scan(&a.ID, &a.TenantID, &a.Kind, &a.ApplicantID, &a.ApplicantName, &a.ApplicantAvatar, &a.TargetType, &a.TargetID,
		&a.Payload, &a.Status, &a.Version, &a.ReviewerID, &a.ReviewComment, &created, &reviewed,
		&a.AssigneeID, &a.AssigneeName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	a.CreatedAt = ts(created)
	if reviewed != nil {
		a.ReviewedAt = ts(*reviewed)
	}
	return &a, nil
}

func (s *Store) GetApproval(ctx context.Context, tenantID, id string) (*domain.Approval, error) {
	return scanApproval(s.Pool.QueryRow(ctx, approvalCols+` WHERE a.tenant_id=$1 AND a.id=$2`, tenantID, id))
}

func (s *Store) ListApprovals(ctx context.Context, tenantID, applicantID, assigneeID, status string) ([]domain.Approval, error) {
	rows, err := s.Pool.Query(ctx, approvalCols+` WHERE a.tenant_id=$1
  AND ($2='' OR a.applicant_id::text=$2)
  AND ($3='' OR a.assignee_id::text=$3)
  AND ($4='' OR a.status=$4)
ORDER BY a.created_at DESC LIMIT 200`, tenantID, applicantID, assigneeID, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *Store) DecideApproval(ctx context.Context, tenantID, id, decision, reviewerID, comment string, version int64) (*domain.Approval, bool, error) {
	status := "approved"
	if decision == "reject" {
		status = "rejected"
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.approval_request SET status=$3, reviewer_id=NULLIF($4,'')::uuid, review_comment=$5,
reviewed_at=now(), updated_at=now(), version=version+1 WHERE tenant_id=$1 AND id=$2 AND status='pending' AND version=$6`,
		tenantID, id, status, reviewerID, comment, version)
	if err != nil {
		return nil, false, err
	}
	if tag.RowsAffected() != 1 {
		return nil, false, nil
	}
	a, err := s.GetApproval(ctx, tenantID, id)
	return a, err == nil, err
}

// CancelApproval 申请人撤回：条件更新 pending → cancelled（0 行 = 已被处理）。
// ListApprovalsHandledBy 按 reviewer_id 过滤（历史列表只在 SQL 里筛才有上限意义）。
func (s *Store) ListApprovalsHandledBy(ctx context.Context, tenantID, reviewerID string, limit int) ([]domain.Approval, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := s.Pool.Query(ctx, approvalCols+` WHERE a.tenant_id=$1 AND a.reviewer_id=NULLIF($2,'')::uuid
  AND a.status <> 'pending'
ORDER BY a.created_at DESC LIMIT $3`, tenantID, reviewerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Approval, 0, limit)
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *Store) CancelApproval(ctx context.Context, tenantID, id, applicantID string) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE cp.approval_request
SET status='cancelled', version=version+1, updated_at=now()
WHERE tenant_id=$1 AND id=$2 AND applicant_id=$3 AND status='pending'`, tenantID, id, applicantID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	return true, tx.Commit(ctx)
}

func (s *Store) AppendAudit(ctx context.Context, tenantID string, a *domain.Audit) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO cp.audit_log (id,tenant_id,actor_type,actor_id,action,resource_type,resource_id,decision,detail,trace_id)
VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		tenantID, a.ActorType, a.ActorID, a.Action, a.ResourceType, a.ResourceID, a.Decision, jsonArg(a.Detail), a.TraceID)
	return err
}

func (s *Store) ListAudit(ctx context.Context, tenantID string, limit int, action string) ([]domain.Audit, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.Pool.Query(ctx, `SELECT a.id::text,a.actor_type,COALESCE(a.actor_id,''),COALESCE(am.display_name,''),a.action,
COALESCE(a.resource_type,''),COALESCE(a.resource_id,''),COALESCE(a.decision,''),a.detail,COALESCE(a.trace_id,''),a.occurred_at
FROM cp.audit_log a LEFT JOIN cp.member am ON am.id::text = a.actor_id
WHERE a.tenant_id=$1 AND ($2='' OR a.action=$2) ORDER BY a.occurred_at DESC LIMIT $3`, tenantID, action, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Audit
	for rows.Next() {
		var a domain.Audit
		var at time.Time
		if err := rows.Scan(&a.ID, &a.ActorType, &a.ActorID, &a.ActorName, &a.Action, &a.ResourceType, &a.ResourceID,
			&a.Decision, &a.Detail, &a.TraceID, &at); err != nil {
			return nil, err
		}
		a.OccurredAt = ts(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---------- 企业级治理 v2 ----------

const agentCols = `SELECT e.id,e.tenant_id,e.name,e.display_name,e.mode,e.owner_id,e.visibility_scope,e.status,
COALESCE(e.current_version_id::text,''),COALESCE(e.basic_config,'{}'),COALESCE(e.draft_dsl,'null'),COALESCE(e.draft_dsl_hash,''),e.updated_at,
COALESCE(om.display_name,''),COALESCE(om.email,''),COALESCE(om.avatar_url,''),COALESCE(e.team_leader_id::text,''),
COALESCE(NULLIF(tl.team_name,''),NULLIF(om.team_name,''),COALESCE(mgr.team_name,''),''),e.created_at,
(SELECT count(*) FROM cp.channel_binding cb WHERE cb.employee_id=e.id),
mf.created_at,
(SELECT count(*) FROM cp.member_favorite f WHERE f.tenant_id=e.tenant_id AND f.employee_id=e.id)
FROM cp.employee e
LEFT JOIN cp.member om ON om.id=e.owner_id
LEFT JOIN cp.member tl ON tl.id=e.team_leader_id
LEFT JOIN cp.member mgr ON mgr.id=om.manager_id
LEFT JOIN cp.member_favorite mf ON mf.tenant_id=$1 AND mf.member_id=$2 AND mf.employee_id=e.id`

func scanAgent(row pgx.Row) (*domain.Employee, error) {
	var e domain.Employee
	var updated, created time.Time
	var favAt *time.Time
	if err := row.Scan(&e.ID, &e.TenantID, &e.Name, &e.DisplayName, &e.Mode, &e.OwnerID, &e.VisibilityScope, &e.Status,
		&e.CurrentVersionID, &e.BasicConfig, &e.DraftDSL, &e.DraftDSLHash, &updated,
		&e.OwnerName, &e.OwnerEmail, &e.OwnerAvatar, &e.TeamLeaderID, &e.TeamName, &created,
		&e.ChannelCount, &favAt, &e.FavoriteCount); err != nil {
		return nil, err
	}
	e.UpdatedAt, e.CreatedAt = ts(updated), ts(created)
	e.IsFavorited = favAt != nil
	if favAt != nil {
		e.FavoritedAt = ts(*favAt)
	}
	return &e, nil
}

func (s *Store) SetFavorite(ctx context.Context, tenantID, memberID, employeeID string, on bool) (string, int, error) {
	var at time.Time
	if on {
		err := s.Pool.QueryRow(ctx, `INSERT INTO cp.member_favorite (tenant_id,member_id,employee_id)
VALUES ($1,$2,$3) ON CONFLICT DO NOTHING RETURNING created_at`, tenantID, memberID, employeeID).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			err = s.Pool.QueryRow(ctx, `SELECT created_at FROM cp.member_favorite
WHERE tenant_id=$1 AND member_id=$2 AND employee_id=$3`, tenantID, memberID, employeeID).Scan(&at)
		}
		if err != nil {
			return "", 0, err
		}
	} else if _, err := s.Pool.Exec(ctx, `DELETE FROM cp.member_favorite
WHERE tenant_id=$1 AND member_id=$2 AND employee_id=$3`, tenantID, memberID, employeeID); err != nil {
		return "", 0, err
	}
	var count int
	if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM cp.member_favorite
WHERE tenant_id=$1 AND employee_id=$2`, tenantID, employeeID).Scan(&count); err != nil {
		return "", 0, err
	}
	if !on {
		return "", count, nil
	}
	return ts(at), count, nil
}

func (s *Store) SetEmployeeTeamLeader(ctx context.Context, tenantID, id, leaderID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE cp.employee
SET team_leader_id=NULLIF($3,'')::uuid, updated_at=now() WHERE tenant_id=$1 AND id=$2`, tenantID, id, leaderID)
	return err
}

func (s *Store) TransferEmployeeOwner(ctx context.Context, tenantID, id, newOwnerID string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE cp.employee SET owner_id=$3, updated_at=now()
WHERE tenant_id=$1 AND id=$2`, tenantID, id, newOwnerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// ListAgents 支持作用域 / 收藏 / 排序；sort/order 走白名单，防 SQL 注入。
func (s *Store) ListAgents(ctx context.Context, tenantID, memberID, view, sortKey, order string) ([]domain.Employee, error) {
	where := ` WHERE e.tenant_id=$1`
	switch view {
	case "mine":
		where += ` AND e.owner_id=$2`
	case "team":
		where += ` AND (e.team_leader_id=$2 OR EXISTS (SELECT 1 FROM cp.member m WHERE m.id=e.owner_id AND m.manager_id=$2))`
	case "org":
		where += ` AND e.status='published'`
	case "all":
	default:
		where += ` AND e.status='published' AND (e.owner_id=$2 OR (
   e.visibility_scope='all'
   OR (e.visibility_scope='team' AND e.team_leader_id IS NOT NULL AND (e.team_leader_id=$2 OR EXISTS (
       SELECT 1 FROM cp.member m WHERE m.id=$2 AND m.manager_id=e.team_leader_id)))
   OR EXISTS (SELECT 1 FROM cp.resource_acl a WHERE a.tenant_id=$1 AND a.resource_type='employee'
       AND a.resource_id=e.id AND a.effect='allow' AND a.subject_id = ANY(ARRAY['user:'||$2::text,$2::text]))))`
	}
	cols := map[string]string{
		"updated_at": "e.updated_at", "created_at": "e.created_at",
		"favorites": "(SELECT count(*) FROM cp.member_favorite f WHERE f.employee_id=e.id)", "favorited_at": "mf.created_at",
	}
	col := cols[sortKey]
	if col == "" {
		col = "e.updated_at"
	}
	dir := "DESC"
	if order == "asc" {
		dir = "ASC"
	}
	prefix := ""
	if sortKey == "" {
		prefix = `(mf.created_at IS NOT NULL) DESC, mf.created_at DESC NULLS LAST, `
	}
	rows, err := s.Pool.Query(ctx, agentCols+where+` ORDER BY `+prefix+col+` `+dir+`, e.updated_at DESC`, tenantID, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Employee{}
	for rows.Next() {
		e, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}
