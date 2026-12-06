package grpc

import (
	"context"
	"testing"

	runtimev1 "staffbot/contracts/gen/go/staffbot/runtime/v1"
)

// 每条业务结果都必须映射到自己那个枚举；未知结果必须报错而不是默认 RESUMED。
// 这个默认值曾经把 INVALID_FORM 静默变成「已恢复」，前端于是轮询一个不动的 run。
func TestResumeResultMapping(t *testing.T) {
	cases := map[string]runtimev1.ResumeRunResponse_Result{
		"RESUMED":      runtimev1.ResumeRunResponse_RESUMED,
		"DUPLICATE":    runtimev1.ResumeRunResponse_DUPLICATE,
		"CONFLICT":     runtimev1.ResumeRunResponse_CONFLICT,
		"EXPIRED":      runtimev1.ResumeRunResponse_EXPIRED,
		"DENIED":       runtimev1.ResumeRunResponse_NOT_ALLOWED,
		"NOT_ALLOWED":  runtimev1.ResumeRunResponse_NOT_ALLOWED,
		"INVALID_FORM": runtimev1.ResumeRunResponse_INVALID_FORM,
	}
	for in, want := range cases {
		got, err := resumeResultOf(in)
		if err != nil || got != want {
			t.Fatalf("%s → (%v, %v)，期望 %v", in, got, err, want)
		}
	}
	if got, err := resumeResultOf("SOMETHING_NEW"); err == nil {
		t.Fatalf("未知结果必须报错（不能静默变成 %v）", got)
	}
	if _, err := resumeResultOf(""); err == nil {
		t.Fatal("空结果也必须报错")
	}
}

// 会话历史必须 fail-closed：没有主体（member_id 空）时直接拒绝，
// 不能「传空就返回全部」——那等于把所有人的会话暴露给任何一个调用方。
func TestConversationQueriesRequireMember(t *testing.T) {
	s := &Server{}
	if _, err := s.ListConversationRuns(context.Background(), &runtimev1.ListConversationRunsRequest{
		TenantId: "t", EmployeeId: "e", ConversationKey: "studio|e|s"}); err == nil {
		t.Fatal("缺 member_id 必须拒绝")
	}
	if _, err := s.ListConversations(context.Background(), &runtimev1.ListConversationsRequest{
		TenantId: "t", EmployeeId: "e"}); err == nil {
		t.Fatal("缺 member_id 必须拒绝")
	}
}
