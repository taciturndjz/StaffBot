package grpc

import (
	"context"
	"testing"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
	controlv1 "staffbot/contracts/gen/go/staffbot/control/v1"
	"staffbot/services/control-plane/app"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// authzStore 只提供 gRPC 鉴权需要的方法。
type authzStore struct {
	ports.Store
	member *domain.Member
}

func (s *authzStore) MemberByID(context.Context, string, string) (*domain.Member, error) {
	cp := *s.member
	return &cp, nil
}

func (s *authzStore) ACL(context.Context, string, string, string) ([]domain.ACLEntry, error) {
	return nil, nil
}

// 回归：im-gateway 通过 gRPC 鉴权时必须 fail-closed（停用 / epoch 漂移），权限来自静态角色矩阵。
func TestGRPCAuthzFailClosed(t *testing.T) {
	store := &authzStore{member: &domain.Member{
		ID: "m1", TenantID: "t1", Roles: []string{domain.RoleAdmin}, Status: "active", PermEpoch: 3,
	}}
	srv := &Server{Svc: app.New(store, nil, nil, "t1", nil)}
	req := func(epoch int64) *controlv1.CheckRequest {
		return &controlv1.CheckRequest{
			Principal: &commonv1.Principal{TenantId: "t1", MemberId: "m1", PermEpoch: epoch},
			Action:    domain.PermApprovalDecide,
		}
	}

	res, err := srv.Check(context.Background(), req(3))
	if err != nil || !res.Allowed {
		t.Fatalf("admin 应可审批: %+v err=%v", res, err)
	}

	// epoch 漂移（旧 Token）→ 直接拒绝
	res, err = srv.Check(context.Background(), req(1))
	if err != nil || res.Allowed || res.Reason != "epoch_mismatch" {
		t.Fatalf("epoch 漂移应 fail-closed: %+v err=%v", res, err)
	}

	// 停用 → 直接拒绝
	store.member.Status = "disabled"
	res, _ = srv.Check(context.Background(), req(3))
	if res.Allowed || res.Reason != "member_disabled" {
		t.Fatalf("停用应 fail-closed: %+v", res)
	}

	// 普通成员没有审批权
	store.member.Status, store.member.Roles = "active", []string{domain.RoleMember}
	res, _ = srv.Check(context.Background(), req(3))
	if res.Allowed {
		t.Fatalf("member 不应有审批权: %+v", res)
	}
}
