package app

import (
	"context"
	"strings"
	"testing"

	"staffbot/services/control-plane/domain"
)

// 单步审批的四条硬守卫必须各自可证伪（-race 之外的"变异自证"清单在这里）。
//
// 每一条都对应一个具体事故形态：
//   - 自审：申请人自己批自己 → 权限体系形同虚设；
//   - 池隔离：团队管理员批企业池里的单 → 跨团队越权；
//   - 驳回无理由：审批记录无法审计；
//   - 乐观锁：两个管理员同批 → 副作用执行两次；
//   - TOCTOU：批准瞬间 Agent 已被紧急下线 → 已下线资产被发布。
func TestDecideApprovalGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("禁止自审", func(t *testing.T) {
		_, svc, _, leader, member := seedTeam(t)
		emp, err := svc.CreateEmployee(ctx, member, specInput("自审用例"))
		if err != nil {
			t.Fatal(err)
		}
		ap, err := svc.SubmitApproval(ctx, member, emp.ID, "请上线")
		if err != nil {
			t.Fatal(err)
		}
		// 申请人（member）没有 approval.decide，先给出该权限也无法绕开自审。
		_, err = svc.DecideApproval(ctx, leader, ap.ID, "approve", "ok", ap.Version)
		if err != nil {
			t.Fatalf("前置条件：Leader 应可批准: %v", err)
		}
		// 重新造一张：这次由申请人自己尝试（先把 owner 提升为 admin 以便过 gate）。
		emp2, _ := svc.CreateEmployee(ctx, member, specInput("自审用例2"))
		ap2, err := svc.SubmitApproval(ctx, member, emp2.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		var e *AppError
		if _, err := svc.DecideApproval(ctx, domain.Principal{TenantID: "t1", MemberID: member.MemberID, Roles: []string{domain.RoleAdmin}},
			ap2.ID, "approve", "self", ap2.Version); err == nil {
			t.Fatal("申请人自审必须被拒")
		} else if !asAppErrorOK(err, &e) || e.Code != "SB-AUTHZ-1007" {
			t.Fatalf("应 SB-AUTHZ-1007，实际 %v", err)
		}
	})

	t.Run("驳回必须填理由", func(t *testing.T) {
		_, svc, _, leader, member := seedTeam(t)
		emp, _ := svc.CreateEmployee(ctx, member, specInput("驳回无理由"))
		ap, err := svc.SubmitApproval(ctx, member, emp.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DecideApproval(ctx, leader, ap.ID, "reject", "   ", ap.Version); err == nil {
			t.Fatal("空理由驳回必须 422")
		} else if e, ok := err.(*AppError); !ok || e.Status != 422 {
			t.Fatalf("应 422，实际 %v", err)
		}
	})

	t.Run("乐观锁：旧 version 必须 409", func(t *testing.T) {
		store, svc, _, leader, member := seedTeam(t)
		emp, _ := svc.CreateEmployee(ctx, member, specInput("CAS 用例"))
		ap, err := svc.SubmitApproval(ctx, member, emp.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		// 先推进一次（批准），再拿旧 version 重复提交：必须 409 且不重复执行副作用。
		if _, err := svc.DecideApproval(ctx, leader, ap.ID, "approve", "ok", ap.Version); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DecideApproval(ctx, leader, ap.ID, "approve", "ok", ap.Version); err == nil {
			t.Fatal("旧 version 必须 409")
		} else if e, ok := err.(*AppError); !ok || e.Status != 409 {
			t.Fatalf("应 409，实际 %v", err)
		}
		if got, _ := store.GetApproval(ctx, "t1", ap.ID); got.ReviewerID != leader.MemberID {
			t.Fatalf("重复批准不得改写 reviewer: %+v", got)
		}
	})

	t.Run("企业池：团队管理员不可批", func(t *testing.T) {
		_, svc, ea, leader, _ := seedTeam(t)
		_, other := mustLogin(t, svc, "other@staffbot.dev", "Other@123456") // 无直属管理员 → 进企业池
		emp, _ := svc.CreateEmployee(ctx, other, specInput("企业池用例"))
		ap, err := svc.SubmitApproval(ctx, other, emp.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if ap.AssigneeID != "" {
			t.Fatalf("前置条件：应进企业管理员池，实际 assignee=%q", ap.AssigneeID)
		}
		if _, err := svc.DecideApproval(ctx, leader, ap.ID, "approve", "ok", ap.Version); err == nil {
			t.Fatal("团队管理员不得批企业池")
		} else if e, ok := err.(*AppError); !ok || e.Status != 403 {
			t.Fatalf("应 403，实际 %v", err)
		}
		if _, err := svc.DecideApproval(ctx, ea, ap.ID, "approve", "ok", ap.Version); err != nil {
			t.Fatalf("企业管理员应可批企业池: %v", err)
		}
	})

	t.Run("TOCTOU：目标 Agent 已下线则拒批", func(t *testing.T) {
		_, svc, ea, leader, member := seedTeam(t)
		emp, _ := svc.CreateEmployee(ctx, member, specInput("TOCTOU 用例"))
		ap, err := svc.SubmitApproval(ctx, member, emp.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.DisableEmployee(ctx, ea, emp.ID, "紧急下线"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DecideApproval(ctx, leader, ap.ID, "approve", "ok", ap.Version); err == nil {
			t.Fatal("目标已下线时必须拒批")
		} else if e, ok := err.(*AppError); !ok || e.Status != 409 || !strings.Contains(e.Message, "下线") {
			t.Fatalf("应 409 且说明下线，实际 %v", err)
		}
	})
}

// asAppErrorOK 是 asAppError 的布尔版本（不想在每个子用例里 t.Fatal）。
func asAppErrorOK(err error, out **AppError) bool {
	e, ok := err.(*AppError)
	if ok {
		*out = e
	}
	return ok
}
