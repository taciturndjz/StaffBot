package app

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	jwtkit "staffbot/kit/jwt"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// testSpecJSON 是最小合法 AgentSpec（创建/保存用例共用；唯一文档类型，没有 schema_version）。
func testSpecJSON(displayName string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"identity": map[string]any{"display_name": displayName, "soul_md": "你是测试 Agent。"},
		"model":    map[string]any{"route": "route:default-chat"},
	})
	return raw
}

// specInput 是 POST /agents 的便捷信封（spec 是唯一文档字段）。
func specInput(displayName string) BasicInput { return BasicInput{Spec: testSpecJSON(displayName)} }

// specWithRoute 是「指定模型路由」的最小规格。
func specWithRoute(displayName, route string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"identity": map[string]any{"display_name": displayName, "soul_md": "你是测试 Agent。"},
		"model":    map[string]any{"route": route},
	})
	return raw
}

// specInputMode 带权限模式的信封（模式是个人偏好，不改变其它维度）。
func specInputMode(displayName, mode string) BasicInput {
	raw, _ := json.Marshal(map[string]any{
		"identity":   map[string]any{"display_name": displayName, "soul_md": "你是测试 Agent。"},
		"model":      map[string]any{"route": "route:default-chat"},
		"guardrails": map[string]any{"default_permission_mode": mode},
	})
	return BasicInput{Spec: raw}
}

// memStore 是 auth / RBAC / 审批用例的内存存储（只实现被调用到的方法，其余由内嵌接口兜底）。
type memStore struct {
	ports.Store
	mu          sync.Mutex
	members     map[string]*domain.Member
	roles       map[string][]string // memberID → role names（单角色为主，允许历史多角色）
	rolePerms   map[string][]string // role → permission keys
	employees   map[string]*domain.Employee
	versions    []*domain.Version
	bindings    map[string][]domain.Binding
	acl         map[string][]domain.ACLEntry
	approvals   map[string]*domain.Approval
	audits      []domain.Audit
	favorites   map[string]bool
	teams       map[string]*domain.Team
	modelRoutes map[string]*domain.ModelRoute
	userModes   map[string]string
	knowledge   map[string]*domain.KnowledgeSource
	notify      map[string]*domain.IMNotifyConfig
	// chunks: sourceID → 切片（含向量），检索时按调用方给的相关度打分（测试不跑真向量）。
	chunks map[string][]memChunk
}

// memChunk 是切片 + 向量；检索用例里用「与 query 向量点积」模拟余弦，够验 ACL 与排序。
type memChunk struct {
	chunk domain.Chunk
	vec   []float32
}

func newMemStore() *memStore {
	return &memStore{
		members: map[string]*domain.Member{}, roles: map[string][]string{},
		employees: map[string]*domain.Employee{}, bindings: map[string][]domain.Binding{},
		acl: map[string][]domain.ACLEntry{}, approvals: map[string]*domain.Approval{},
		teams: map[string]*domain.Team{}, modelRoutes: map[string]*domain.ModelRoute{},
		knowledge: map[string]*domain.KnowledgeSource{},
		notify:    map[string]*domain.IMNotifyConfig{},
		rolePerms: map[string][]string{
			domain.RoleMember: {domain.PermEmployeeUse, domain.PermEmployeeCreate, domain.PermEmployeeEdit, domain.PermRunViewOwn},
			domain.RoleAdmin: {domain.PermEmployeeUse, domain.PermEmployeeCreate, domain.PermEmployeeEdit, domain.PermEmployeePublish,
				domain.PermEmployeeChannelBind, domain.PermACLManage, domain.PermEmployeeDelete, domain.PermApprovalDecide,
				domain.PermRunViewOwn, domain.PermRunViewAll, domain.PermRunInspect, domain.PermEmployeeGovern, domain.PermMemberManage},
			domain.RoleEnterpriseAdmin: domain.AllPermissionKeys(),
		},
	}
}

func (m *memStore) addMember(id, email, password string, roles ...string) *domain.Member {
	hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	mem := &domain.Member{ID: id, TenantID: "t1", Email: email, DisplayName: email,
		Roles: roles, PermEpoch: 1, Status: "active", PasswordHash: string(hash)}
	m.members[id] = mem
	m.roles[id] = append([]string{}, roles...)
	return mem
}

func (m *memStore) memberCopy(id string) *domain.Member {
	mem, ok := m.members[id]
	if !ok {
		return nil
	}
	cp := *mem
	cp.Roles = append([]string{}, m.roles[id]...)
	if mem.ManagerID != "" {
		if mgr, ok := m.members[mem.ManagerID]; ok {
			cp.ManagerName = mgr.DisplayName
		}
	}
	return &cp
}

func (m *memStore) MemberByEmail(_ context.Context, _, email string) (*domain.Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, mem := range m.members {
		if mem.Email == email {
			return m.memberCopy(id), nil
		}
	}
	return nil, domain.ErrNotFound
}

func (m *memStore) MemberByID(_ context.Context, _, id string) (*domain.Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.memberCopy(id)
	if cp == nil {
		return nil, domain.ErrNotFound
	}
	return cp, nil
}

func (m *memStore) ListMembersPage(_ context.Context, tenantID, afterID string, limit int) ([]domain.Member, error) {
	all, err := m.ListMembers(context.Background(), tenantID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	out := make([]domain.Member, 0, limit)
	for _, x := range all {
		if afterID != "" && x.ID <= afterID {
			continue
		}
		out = append(out, x)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (m *memStore) CountTenants(context.Context) (int, error) { return 1, nil }

func (m *memStore) MemberTeamMap(_ context.Context, tenantID string) (map[string]string, error) {
	all, err := m.ListMembers(context.Background(), tenantID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(all))
	for _, x := range all {
		out[x.ID] = x.TeamName
	}
	return out, nil
}

func (m *memStore) ListMembers(context.Context, string) ([]domain.Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Member, 0, len(m.members))
	ids := make([]string, 0, len(m.members))
	for id := range m.members {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out = append(out, *m.memberCopy(id))
	}
	return out, nil
}

func (m *memStore) CreateMember(_ context.Context, mem *domain.Member, roleNames []string, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.members {
		if existing.Email == mem.Email {
			return domain.ErrConflict
		}
	}
	cp := *mem
	m.members[mem.ID] = &cp
	m.roles[mem.ID] = append([]string{}, roleNames...)
	return nil
}

func (m *memStore) UpdateMemberPassword(_ context.Context, _, memberID, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	mem, ok := m.members[memberID]
	if !ok {
		return domain.ErrNotFound
	}
	mem.PasswordHash = hash
	return nil
}

func (m *memStore) UpdateMemberProfile(_ context.Context, _, memberID, displayName, avatarURL, teamName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	mem, ok := m.members[memberID]
	if !ok {
		return domain.ErrNotFound
	}
	if displayName != "" {
		mem.DisplayName = displayName
	}
	mem.AvatarURL = avatarURL
	if teamName != "" {
		mem.TeamName = teamName
	}
	return nil
}

func (m *memStore) UpdateMemberStatus(_ context.Context, _, memberID, status string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mem, ok := m.members[memberID]
	if !ok {
		return 0, domain.ErrNotFound
	}
	mem.Status = status
	mem.PermEpoch++
	return mem.PermEpoch, nil
}

func (m *memStore) UpdateMemberManager(_ context.Context, _, memberID, managerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	mem, ok := m.members[memberID]
	if !ok {
		return domain.ErrNotFound
	}
	if managerID == memberID {
		return fmt.Errorf("manager 不能是本人")
	}
	mem.ManagerID = managerID
	return nil
}

func (m *memStore) CountActiveEnterpriseAdmins(_ context.Context, _ string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id, mem := range m.members {
		if mem.Status != "active" {
			continue
		}
		for _, r := range m.roles[id] {
			if r == domain.RoleEnterpriseAdmin {
				n++
				break
			}
		}
	}
	return n, nil
}

func (m *memStore) EscalatePendingApprovals(_ context.Context, _, fromAssigneeID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, a := range m.approvals {
		if a.Status != "pending" || a.AssigneeID != fromAssigneeID {
			continue
		}
		a.AssigneeID = ""
		a.Payload = []byte(strings.Replace(string(a.Payload), "{", `{"routing_note":"原直属管理员已变更或停用，自动升级至企业管理员审批",`, 1))
		n++
	}
	return n, nil
}

func (m *memStore) SetMemberRoles(_ context.Context, _, memberID string, roles []string, _ string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mem, ok := m.members[memberID]
	if !ok {
		return 0, domain.ErrNotFound
	}
	m.roles[memberID] = domain.NormalizeRoles(roles)
	mem.Roles = m.roles[memberID]
	// 与 pg 同语义：角色切换只递增一次 epoch。
	mem.PermEpoch++
	return mem.PermEpoch, nil
}

func (m *memStore) BumpMemberEpochs(_ context.Context, _ string, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		if mem, ok := m.members[id]; ok {
			mem.PermEpoch++
		}
	}
	return nil
}

func (m *memStore) CreateEmployee(_ context.Context, e *domain.Employee) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.employees {
		if existing.Name == e.Name {
			return fmt.Errorf("duplicate key")
		}
	}
	cp := *e
	m.employees[e.ID] = &cp
	return nil
}

func (m *memStore) GetEmployee(_ context.Context, tenantID, id string) (*domain.Employee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.employees[id]
	// 复刻 SQL 的租户等值条件：跨租户一律 ErrNotFound（不泄露存在性）。
	if !ok || (tenantID != "" && e.TenantID != "" && e.TenantID != tenantID) {
		return nil, domain.ErrNotFound
	}
	cp := *e
	return &cp, nil
}

func (m *memStore) ListEmployees(_ context.Context, _, memberID, mode string) ([]domain.Employee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Employee, 0, len(m.employees))
	for _, e := range m.employees {
		switch mode {
		case "all":
		case "mine":
			if e.OwnerID != memberID {
				continue
			}
		default: // visible
			if e.OwnerID != memberID && e.VisibilityScope != "all" {
				continue
			}
		}
		out = append(out, *e)
	}
	return out, nil
}

func (m *memStore) SaveEmployeeDraft(_ context.Context, id, displayName, mode string, basic, rawDSL []byte, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.employees[id]
	if !ok {
		return domain.ErrNotFound
	}
	if displayName != "" {
		e.DisplayName = displayName
	}
	if mode != "" {
		e.Mode = mode
	}
	if len(basic) > 0 {
		e.BasicConfig = basic
	}
	if len(rawDSL) > 0 {
		e.DraftDSL = rawDSL
	}
	if hash != "" {
		e.DraftDSLHash = hash
	}
	return nil
}

func (m *memStore) UpdateEmployeeStatus(_ context.Context, id, from, to string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.employees[id]
	if !ok || e.Status != from {
		return false, nil
	}
	e.Status = to
	return true, nil
}

func (m *memStore) SetEmployeePublished(_ context.Context, id, versionID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.employees[id]
	if !ok {
		return false, nil
	}
	e.Status, e.CurrentVersionID = domain.StatusPublished, versionID
	return true, nil
}

func (m *memStore) DeleteEmployee(_ context.Context, _, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.employees[id]; !ok {
		return domain.ErrNotFound
	}
	delete(m.employees, id)
	delete(m.bindings, id)
	delete(m.acl, id)
	kept := m.versions[:0]
	for _, v := range m.versions {
		if v.EmployeeID != id {
			kept = append(kept, v)
		}
	}
	m.versions = kept
	for _, a := range m.approvals {
		if a.TargetType == "employee" && a.TargetID == id && a.Status == "pending" {
			a.Status = "cancelled"
		}
	}
	return nil
}

func (m *memStore) ListApprovalsHandledBy(_ context.Context, _, reviewerID string, limit int) ([]domain.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []domain.Approval{}
	for _, a := range m.approvals {
		if a.Status != "pending" && a.ReviewerID == reviewerID {
			out = append(out, *a)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memStore) CancelApproval(_ context.Context, _, id, applicantID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.approvals[id]
	if !ok || a.ApplicantID != applicantID || a.Status != "pending" {
		return false, nil
	}
	a.Status = "cancelled"
	a.Version++
	return true, nil
}

func (m *memStore) SetEmployeeVisibility(_ context.Context, id, scope string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.employees[id]
	if !ok {
		return domain.ErrNotFound
	}
	e.VisibilityScope = scope
	return nil
}

func (m *memStore) ACL(_ context.Context, _, _, resourceID string) ([]domain.ACLEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.ACLEntry{}, m.acl[resourceID]...), nil
}

func (m *memStore) ReplaceACL(_ context.Context, _, _, resourceID string, entries []domain.ACLEntry, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acl[resourceID] = append([]domain.ACLEntry{}, entries...)
	return nil
}

func (m *memStore) CreateVersion(_ context.Context, v *domain.Version) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	v.Version = int64(len(m.versions) + 1)
	m.versions = append(m.versions, v)
	return nil
}

func (m *memStore) GetVersion(_ context.Context, _, id string) (*domain.Version, error) {
	for _, v := range m.versions {
		if v.ID == id {
			return v, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (m *memStore) LatestVersion(_ context.Context, employeeID string) (*domain.Version, error) {
	var last *domain.Version
	for _, v := range m.versions {
		if v.EmployeeID == employeeID {
			last = v
		}
	}
	if last == nil {
		return nil, domain.ErrNotFound
	}
	return last, nil
}

func (m *memStore) ReplaceBindings(_ context.Context, employeeID string, channelIDs []string, rule []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Binding, 0, len(channelIDs))
	for i, id := range channelIDs {
		out = append(out, domain.Binding{ID: fmt.Sprintf("b%d", i), EmployeeID: employeeID, ChannelID: id, TriggerRule: rule})
	}
	m.bindings[employeeID] = out
	return nil
}

func (m *memStore) Bindings(_ context.Context, employeeID string) ([]domain.Binding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.Binding{}, m.bindings[employeeID]...), nil
}

func (m *memStore) CreateApproval(_ context.Context, a *domain.Approval) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *a
	m.approvals[a.ID] = &cp
	return nil
}

func (m *memStore) GetApproval(_ context.Context, _, id string) (*domain.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.approvals[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *a
	if a.AssigneeID != "" {
		if mem, ok := m.members[a.AssigneeID]; ok {
			cp.AssigneeName = mem.DisplayName
		}
	}
	return &cp, nil
}

func (m *memStore) ListApprovals(_ context.Context, _, applicantID, assigneeID, status string) ([]domain.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []domain.Approval{}
	for _, a := range m.approvals {
		if applicantID != "" && a.ApplicantID != applicantID {
			continue
		}
		if assigneeID != "" && a.AssigneeID != assigneeID {
			continue
		}
		if status != "" && a.Status != status {
			continue
		}
		cp := *a
		if a.AssigneeID != "" {
			if mem, ok := m.members[a.AssigneeID]; ok {
				cp.AssigneeName = mem.DisplayName
			}
		}
		out = append(out, cp)
	}
	return out, nil
}

func (m *memStore) DecideApproval(_ context.Context, _, id, decision, reviewerID, comment string, version int64) (*domain.Approval, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.approvals[id]
	if !ok || a.Status != "pending" || a.Version != version {
		return nil, false, nil
	}
	a.Status = "approved"
	if decision == "reject" {
		a.Status = "rejected"
	}
	a.ReviewerID, a.ReviewComment, a.Version = reviewerID, comment, a.Version+1
	cp := *a
	return &cp, true, nil
}

func (m *memStore) AppendAudit(_ context.Context, _ string, a *domain.Audit) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audits = append(m.audits, *a)
	return nil
}

func (m *memStore) ListAudit(context.Context, string, int, string) ([]domain.Audit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.Audit{}, m.audits...), nil
}

func newAuthSvc(store *memStore) *Service {
	svc := New(store, nil, jwtkit.New([]byte("test-secret-material-0123456789"), time.Hour), "t1", nil)
	svc.Env = "dev"
	// JWT 校验用真实时钟，测试也用真实时钟。
	svc.Now = time.Now
	return svc
}

func mustLogin(t *testing.T, svc *Service, email, password string) (*LoginResult, domain.Principal) {
	t.Helper()
	res, err := svc.Login(context.Background(), email, password)
	if err != nil {
		t.Fatalf("login %s: %v", email, err)
	}
	p, err := svc.Authenticate(context.Background(), "Bearer "+res.Token)
	if err != nil {
		t.Fatalf("authenticate %s: %v", email, err)
	}
	return res, p
}

func signFor(svc *Service, m *domain.Member, epoch int64) string {
	exp := svc.Now().Add(svc.JWT.TTL).Unix()
	return svc.JWT.Sign(jwtkit.Claims{Sub: m.ID, Tid: m.TenantID, Roles: m.Roles, Epoch: epoch, Exp: exp})
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func (m *memStore) UpdateMemberTeam(_ context.Context, _, memberID, teamName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if mem, ok := m.members[memberID]; ok {
		mem.TeamName = teamName
		return nil
	}
	return domain.ErrNotFound
}

func (m *memStore) ListAgents(_ context.Context, _, memberID, view, _, _ string) ([]domain.Employee, error) {
	switch view {
	case "mine":
		return m.ListEmployees(context.Background(), "", memberID, "mine")
	case "team":
		// 与 pg 同语义：本团队 = 我是团队负责人，或 owner 的直属管理员是我。
		m.mu.Lock()
		defer m.mu.Unlock()
		out := []domain.Employee{}
		for _, e := range m.employees {
			leader := e.TeamLeaderID == memberID
			owned := false
			if owner, ok := m.members[e.OwnerID]; ok && owner.ManagerID == memberID {
				owned = true
			}
			if leader || owned {
				out = append(out, *e)
			}
		}
		return out, nil
	case "all", "org":
		return m.ListEmployees(context.Background(), "", memberID, "all")
	default:
		return m.ListEmployees(context.Background(), "", memberID, "visible")
	}
}

func (m *memStore) SetFavorite(_ context.Context, _, memberID, employeeID string, on bool) (string, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.employees[employeeID]; !ok {
		return "", 0, domain.ErrNotFound
	}
	if m.favorites == nil {
		m.favorites = map[string]bool{}
	}
	key := memberID + "|" + employeeID
	if on {
		m.favorites[key] = true
		return "2026-11-19T00:00:00Z", 1, nil
	}
	delete(m.favorites, key)
	return "", 0, nil
}
func (m *memStore) SetEmployeeTeamLeader(_ context.Context, _, id, leaderID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.employees[id]; ok {
		e.TeamLeaderID = leaderID
	}
	return nil
}
func (m *memStore) TransferEmployeeOwner(_ context.Context, _, id, newOwnerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.employees[id]; ok {
		e.OwnerID = newOwnerID
		return nil
	}
	return domain.ErrNotFound
}
func (m *memStore) ListModelRoutes(_ context.Context, tenantID string) ([]domain.ModelRoute, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.ModelRoute
	for _, r := range m.modelRoutes {
		if r.TenantID == tenantID {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memStore) GetModelRoute(_ context.Context, tenantID, id string) (*domain.ModelRoute, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.modelRoutes[id]
	if !ok || r.TenantID != tenantID {
		return nil, domain.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (m *memStore) GetModelRouteByName(_ context.Context, tenantID, name string) (*domain.ModelRoute, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.modelRoutes {
		if r.TenantID == tenantID && r.Name == name {
			cp := *r
			return &cp, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (m *memStore) UpsertModelRoute(_ context.Context, r *domain.ModelRoute) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ex := range m.modelRoutes {
		if ex.TenantID == r.TenantID && ex.Name == r.Name && ex.ID != r.ID {
			return fmt.Errorf("duplicate model route")
		}
	}
	cp := *r
	cp.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.modelRoutes[r.ID] = &cp
	return nil
}

func (m *memStore) DeleteModelRoute(_ context.Context, tenantID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.modelRoutes[id]
	if !ok || r.TenantID != tenantID {
		return domain.ErrNotFound
	}
	delete(m.modelRoutes, id)
	return nil
}

// ---------- 分组字典（测试用内存实现，与 pg 语义一致） ----------

func (m *memStore) ListTeams(context.Context, string) ([]domain.Team, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []domain.Team{}
	for _, t := range m.teams {
		cp := *t
		for _, mem := range m.members {
			if mem.TeamName == t.Name {
				cp.MemberCount++
			}
		}
		out = append(out, cp)
	}
	return out, nil
}

func (m *memStore) TeamByName(_ context.Context, _, name string) (*domain.Team, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.teams {
		if t.Name == name {
			cp := *t
			for _, mem := range m.members {
				if mem.TeamName == name {
					cp.MemberCount++
				}
			}
			return &cp, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (m *memStore) CreateTeam(_ context.Context, t *domain.Team) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.teams {
		if existing.Name == t.Name {
			return domain.ErrConflict
		}
	}
	cp := *t
	m.teams[t.ID] = &cp
	return nil
}

func (m *memStore) UpdateTeam(_ context.Context, t *domain.Team) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.teams[t.ID]
	if !ok {
		return "", domain.ErrNotFound
	}
	cur.Description, cur.LeaderID = t.Description, t.LeaderID
	return cur.Name, nil
}

func (m *memStore) RenameTeamCascade(_ context.Context, _, oldName, newName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := false
	for _, t := range m.teams {
		if t.Name == oldName {
			t.Name = newName
			found = true
		}
	}
	if !found {
		return domain.ErrNotFound
	}
	for _, mem := range m.members {
		if mem.TeamName == oldName {
			mem.TeamName = newName
		}
	}
	return nil
}

func (m *memStore) DeleteTeam(_ context.Context, _, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.teams[id]; !ok {
		return domain.ErrNotFound
	}
	delete(m.teams, id)
	return nil
}

func (m *memStore) CountTeamMembers(_ context.Context, _, name string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, mem := range m.members {
		if mem.TeamName == name {
			n++
		}
	}
	return n, nil
}

func (m *memStore) MoveMembersToTeam(_ context.Context, _, from, to string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, mem := range m.members {
		if mem.TeamName == from {
			mem.TeamName = to
			n++
		}
	}
	return n, nil
}

// ---------- 知识源 ----------

func (m *memStore) ListKnowledgeSources(_ context.Context, tenantID string) ([]domain.KnowledgeSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []domain.KnowledgeSource{}
	for _, k := range m.knowledge {
		if k.TenantID == tenantID {
			cp := *k
			cp.Markdown = ""
			out = append(out, cp)
		}
	}
	return out, nil
}

func (m *memStore) GetKnowledgeSource(_ context.Context, tenantID, id string) (*domain.KnowledgeSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.knowledge[id]
	if !ok || k.TenantID != tenantID {
		return nil, domain.ErrNotFound
	}
	cp := *k
	return &cp, nil
}

func (m *memStore) KnowledgeSourceByTarget(_ context.Context, tenantID, provider, target string) (*domain.KnowledgeSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.knowledge {
		if k.TenantID == tenantID && k.Provider == provider && k.Target == target {
			cp := *k
			return &cp, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (m *memStore) UpsertKnowledgeSource(_ context.Context, k *domain.KnowledgeSource) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *k
	if cp.CreatedAt == "" {
		cp.CreatedAt = "2026-11-21T00:00:00Z"
	}
	cp.SyncedAt = "2026-11-21T00:00:00Z"
	m.knowledge[cp.ID] = &cp
	return nil
}

func (m *memStore) DeleteKnowledgeSource(_ context.Context, tenantID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.knowledge[id]
	if !ok || k.TenantID != tenantID {
		return domain.ErrNotFound
	}
	delete(m.knowledge, id)
	return nil
}

// ---------- 飞书用户授权 ----------

// ---------- IM 通知出口 ----------

func (m *memStore) ListNotifyConfigs(_ context.Context, tenantID string) ([]domain.IMNotifyConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []domain.IMNotifyConfig{}
	for _, c := range m.notify {
		if c.TenantID == tenantID {
			out = append(out, *c)
		}
	}
	return out, nil
}

func (m *memStore) UpsertNotifyConfig(_ context.Context, c *domain.IMNotifyConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *c
	m.notify[cp.ID] = &cp
	return nil
}

func (m *memStore) DeleteNotifyConfig(_ context.Context, tenantID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.notify[id]
	if !ok || c.TenantID != tenantID {
		return domain.ErrNotFound
	}
	delete(m.notify, id)
	return nil
}

func (m *memStore) ReplaceChunks(_ context.Context, tenantID, sourceID, _ string, _ string, chunks []domain.Chunk, vecs [][]float32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.chunks == nil {
		m.chunks = map[string][]memChunk{}
	}
	out := make([]memChunk, 0, len(chunks))
	for i, c := range chunks {
		var v []float32
		if i < len(vecs) {
			v = vecs[i]
		}
		out = append(out, memChunk{chunk: c, vec: v})
	}
	m.chunks[sourceID] = out
	return nil
}

// SearchChunks 复刻 SQL 的向量腿语义：只看可见源、按点积排序、取 topK。
func (m *memStore) SearchChunks(_ context.Context, tenantID, memberID string, allowedTeams []string, canGovern bool,
	sourceIDs []string, vec []float32, topK int, groupScope bool, groupTeam string) ([]domain.RetrievedChunk, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// 群聊作用域：群绑定的部门优先（空则回退提问人本人部门 = allowedTeams[0]）。
	scope := ""
	if len(allowedTeams) > 0 {
		scope = allowedTeams[0]
	}
	if groupScope && groupTeam != "" {
		scope = groupTeam
	}
	visible := map[string]bool{}
	for _, name := range allowedTeams {
		visible[name] = true
	}
	allowed := map[string]bool{}
	for _, id := range sourceIDs {
		k, ok := m.knowledge[id]
		if !ok || k.TenantID != tenantID || k.Status != "ok" {
			continue
		}
		team := teamOfMember(m, k.CreatedBy)
		if groupScope {
			// 木桶原则：群聊只认群作用域团队共享的文档；个人 only_me 与别的团队一律排除。
			if scope != "" && team == scope {
				allowed[id] = true
			}
			continue
		}
		// only_me（team 为空）不命中部门集合；部门集合里的人只能看到自己与子部门。
		if canGovern || k.CreatedBy == memberID || (team != "" && visible[team]) {
			allowed[id] = true
		}
	}
	var out []domain.RetrievedChunk
	for id := range allowed {
		k := m.knowledge[id]
		for _, c := range m.chunks[id] {
			out = append(out, domain.RetrievedChunk{SourceID: id, Title: k.Title,
				Heading: c.chunk.Heading, Text: c.chunk.Text, Score: dot(c.vec, vec)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if topK > 0 && len(out) > topK {
		out = out[:topK]
	}
	return out, nil
}

// SearchChunksBM25 复刻词法腿：按「查询词是否出现在正文」过滤，命中数作为分数。
// 与 tsvector 的 simple 配置语义对齐（精确词面），避免内存实现比 SQL 更宽松导致测试失真。
func (m *memStore) SearchChunksBM25(_ context.Context, tenantID, memberID string, allowedTeams []string, canGovern bool,
	sourceIDs []string, query string, topK int, groupScope bool, groupTeam string) ([]domain.RetrievedChunk, error) {
	vecHits, _ := m.SearchChunks(context.Background(), tenantID, memberID, allowedTeams, canGovern, sourceIDs,
		make([]float32, 384), 0, groupScope, groupTeam)
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	var out []domain.RetrievedChunk
	for _, c := range vecHits {
		score := float64(strings.Count(c.Text+c.Heading, q))
		if score == 0 {
			continue
		}
		c.Score = score
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if topK > 0 && len(out) > topK {
		out = out[:topK]
	}
	return out, nil
}

func (m *memStore) CountChunks(_ context.Context, _ string, sourceID string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.chunks[sourceID]), nil
}

func teamOfMember(m *memStore, memberID string) string {
	if mm, ok := m.members[memberID]; ok {
		return mm.TeamName
	}
	return ""
}

func dot(a, b []float32) float64 {
	var s float64
	for i := range a {
		if i < len(b) {
			s += float64(a[i]) * float64(b[i])
		}
	}
	return s
}

func (m *memStore) GetAgentUserMode(_ context.Context, tenantID, employeeID, memberID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenantID + "|" + employeeID + "|" + memberID
	if v, ok := m.userModes[key]; ok {
		return v, nil
	}
	return "", domain.ErrNotFound
}

func (m *memStore) SetAgentUserMode(_ context.Context, tenantID, employeeID, memberID, mode string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.userModes == nil {
		m.userModes = map[string]string{}
	}
	m.userModes[tenantID+"|"+employeeID+"|"+memberID] = mode
	return nil
}

func (m *memStore) DeleteAgentUserMode(_ context.Context, tenantID, employeeID, memberID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.userModes, tenantID+"|"+employeeID+"|"+memberID)
	return nil
}

// ---------- 强发布门禁（回归 #4）的测试替身 ----------

func (m *memStore) EmployeeNameTaken(_ context.Context, _, ownerID, name string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.employees {
		if e.OwnerID == ownerID && e.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// ---------- 知识源 ----------
