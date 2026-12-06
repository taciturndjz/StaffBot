package app

import (
	"context"
	"testing"

	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

type fakeStore struct {
	ports.Store
	member *domain.Member
}

func (f *fakeStore) MemberByID(context.Context, string, string) (*domain.Member, error) {
	return f.member, nil
}

func principal(roles ...string) domain.Principal {
	return domain.Principal{TenantID: "t1", MemberID: "m1", Roles: roles, DeptIDs: []string{"PLATFORM"}}
}

func TestRBACStaticMatrix(t *testing.T) {
	az := &Authz{Store: &fakeStore{}}
	if r := az.Check(context.Background(), principal(domain.RoleMember), "employee.view", nil); !r.Allowed {
		t.Fatalf("member 应可查看可见员工: %+v", r)
	}
	if r := az.Check(context.Background(), principal(domain.RoleMember), domain.PermApprovalDecide, nil); r.Allowed {
		t.Fatal("member 不应有审批权")
	}
	if r := az.Check(context.Background(), principal(domain.RoleAdmin), domain.PermApprovalDecide, nil); !r.Allowed {
		t.Fatal("admin 应可审批")
	}
	if r := az.Check(context.Background(), principal(domain.RoleAdmin), domain.PermChannelManage, nil); r.Allowed {
		t.Fatal("channel.manage 只归企业管理员")
	}
	if r := az.Check(context.Background(), principal(domain.RoleEnterpriseAdmin), domain.PermChannelManage, nil); !r.Allowed {
		t.Fatal("企业管理员恒全开")
	}
}

func TestDenyOverridesACL(t *testing.T) {
	az := &Authz{Store: &fakeStore{}}
	acl := []domain.ACLEntry{
		{SubjectType: "user", SubjectID: "user:m1", Effect: "allow", Permissions: []string{domain.PermEmployeeEdit}},
		{SubjectType: "dept", SubjectID: "dept:PLATFORM", Effect: "deny", Permissions: []string{domain.PermEmployeeUse}},
	}
	if r := az.Check(context.Background(), principal(domain.RoleMember), "employee.view", acl); r.Allowed {
		t.Fatalf("deny 必须覆盖 allow: %+v", r)
	}
	if r := az.Check(context.Background(), principal(domain.RoleMember), domain.PermEmployeeEdit, acl); !r.Allowed {
		t.Fatalf("显式 allow 应放行: %+v", r)
	}
}

func TestNoGrantIsDenied(t *testing.T) {
	az := &Authz{Store: &fakeStore{}}
	if r := az.Check(context.Background(), principal(domain.RoleMember), domain.PermRoleManage, nil); r.Allowed {
		t.Fatal("没有权限键必须拒绝")
	}
}
