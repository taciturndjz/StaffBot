package cpclient

import (
	"testing"

	"staffbot/services/im-gateway/ports"
)

// 回归：网关侧鉴权必须透传 perm_epoch，否则 control-plane 的 epoch_mismatch 校验永不生效。
func TestPrincipalProtoCarriesPermEpoch(t *testing.T) {
	p := ports.Principal{TenantID: "t1", MemberID: "m1", PermEpoch: 42}
	got := principalProto(p)
	if got.GetTenantId() != "t1" || got.GetMemberId() != "m1" {
		t.Fatalf("身份丢失: %+v", got)
	}
	if got.GetPermEpoch() != 42 {
		t.Fatalf("perm_epoch 未透传: %d", got.GetPermEpoch())
	}
	if principalProto(ports.Principal{}).GetPermEpoch() != 0 {
		t.Fatal("空主体 epoch 应为 0")
	}
}
