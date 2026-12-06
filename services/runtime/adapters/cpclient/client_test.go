package cpclient

import (
	"testing"

	commonv1 "staffbot/contracts/gen/go/staffbot/common/v1"
)

// 会话上下文必须原样进请求：chat_type 丢了 → 私聊口径检索（群聊可能拿到 only_me 资料）；
// group_team 丢了 → 木桶按提问人团队算（跨部门越权）。
func TestNewRetrieveRequestCarriesSessionScope(t *testing.T) {
	p := commonv1.Principal{TenantId: "t1", MemberId: "m1"}
	req := newRetrieveRequest(&p, []string{"src-1"}, "住宿标准", 5, "group", "研发二组")
	if req.GetChatType() != "group" {
		t.Fatalf("chat_type 必须透传: %q", req.GetChatType())
	}
	if req.GetGroupTeam() != "研发二组" {
		t.Fatalf("group_team 必须透传（否则木桶按提问人团队算）: %q", req.GetGroupTeam())
	}
	if req.GetTenantId() != "t1" || req.GetQuery() != "住宿标准" || req.GetTopK() != 5 {
		t.Fatalf("常规字段不能丢: %+v", &req)
	}
	// 私聊：group_team 必须为空（否则私聊会被群作用域误伤）。
	p2 := newRetrieveRequest(&p, nil, "q", 3, "p2p", "")
	if p2.GetGroupTeam() != "" || p2.GetChatType() != "p2p" {
		t.Fatalf("私聊不该带群作用域: chat=%q team=%q", p2.GetChatType(), p2.GetGroupTeam())
	}
}
