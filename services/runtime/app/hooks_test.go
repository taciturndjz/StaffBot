package app

import (
	"context"
	"testing"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
)

// 四档模式 × 审批规则的门矩阵。
//
// 最关键的一条：**bypass 也不能绕过 approval_rules**。
// 2026-11-22 起四档权限模式可以自由切换（不再要求治理权），安全底线就落在这一层——
// 如果这里失守，"自由切换"会直接变成「任何 Agent 都能无限自助执行」。
func TestPreToolUseGateMatrix(t *testing.T) {
	rules := []dsl.ApprovalRule{
		{ToolPattern: "memory.remember", Action: "require_approval"},
		{ToolPattern: "shell.*", Action: "deny"},
	}
	cases := []struct {
		name string
		mode string
		tool string
		want string
	}{
		{"plan 拒写工具", "plan", "memory.remember", dsl.HookRequireApproval},
		{"plan 放行只读工具", "plan", "knowledge.search", dsl.HookAllow},
		{"default 写工具要审批", "default", "memory.remember", dsl.HookRequireApproval},
		{"accept_edits 无规则时放行", "accept_edits", "fs.write", dsl.HookAllow},
		{"bypass 无规则时放行", "bypass", "fs.write", dsl.HookAllow},
		// 这三条是安全底线：规则优先于模式
		{"bypass 仍被 require_approval 拦住", "bypass", "memory.remember", dsl.HookRequireApproval},
		{"bypass 仍被 deny 拦住", "bypass", "shell.exec", dsl.HookDeny},
		{"accept_edits 仍被 deny 拦住", "accept_edits", "shell.exec", dsl.HookDeny},
		// 只读工具永远放行（plan 也要能查资料/反问）
		{"bypass 下 todo_write 放行", "bypass", "todo_write", dsl.HookAllow},
		{"plan 下 sys:ask_user 放行", "plan", "sys:ask_user", dsl.HookAllow},
	}
	for _, tc := range cases {
		h := &agentHooks{
			run: &domain.Run{PermissionMode: tc.mode, ChatType: "p2p"},
			spec: &dsl.AgentSpec{
				Guardrails: dsl.AgentGuardrails{DefaultPermissionMode: tc.mode, ApprovalRules: rules},
			},
		}
		got := h.PreToolUse(context.Background(), dsl.HCToolCall{Name: tc.tool})
		if got.Decision != tc.want {
			t.Fatalf("%s: want %s got %s（%s）", tc.name, tc.want, got.Decision, got.Reason)
		}
	}
}

// 前缀通配只匹配前缀，不能变成「通配一切」。
func TestMatchApprovalRulePatterns(t *testing.T) {
	rules := []dsl.ApprovalRule{
		{ToolPattern: "mcp:ops-cmdb.reset_*", Action: "require_approval"},
		{ToolPattern: "now", Action: "deny"},
	}
	if a, ok := matchApprovalRule(rules, "mcp:ops-cmdb.reset_valve"); !ok || a != "require_approval" {
		t.Fatalf("前缀通配应命中: %s %v", a, ok)
	}
	if _, ok := matchApprovalRule(rules, "mcp:ops-cmdb.read"); ok {
		t.Fatal("非前缀不应命中")
	}
	if _, ok := matchApprovalRule(rules, "now_extra"); ok {
		t.Fatal("精确匹配不应吃掉后缀不同的工具名")
	}
	if _, ok := matchApprovalRule(nil, "anything"); ok {
		t.Fatal("无规则时不应命中")
	}
}

// 规则越严格越优先，不靠书写顺序：`* → require_approval` 在前也拦不住后面的 `memory.* → deny`。
func TestApprovalRulesStrictestWins(t *testing.T) {
	cases := []struct {
		name  string
		rules []dsl.ApprovalRule
		tool  string
		want  string
	}{
		{
			name: "宽规则在前也必须取 deny",
			rules: []dsl.ApprovalRule{
				{ToolPattern: "*", Action: "require_approval"},
				{ToolPattern: "memory.*", Action: "deny"},
			},
			tool: "memory.remember", want: "deny",
		},
		{
			name: "deny 在前、宽 allow 在后仍是 deny",
			rules: []dsl.ApprovalRule{
				{ToolPattern: "shell.*", Action: "deny"},
				{ToolPattern: "*", Action: "allow"},
			},
			tool: "shell.exec", want: "deny",
		},
		{
			name: "同严格度下精确匹配优先（便于给单条工具单独定级）",
			rules: []dsl.ApprovalRule{
				{ToolPattern: "memory.*", Action: "require_approval"},
				{ToolPattern: "memory.forget", Action: "deny"},
			},
			tool: "memory.forget", want: "deny",
		},
		{
			name: "未知 action 被忽略，不当作 allow",
			rules: []dsl.ApprovalRule{
				{ToolPattern: "*", Action: "maybe"},
			},
			tool: "fs.write", want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := matchApprovalRule(tc.rules, tc.tool)
			if tc.want == "" {
				if ok {
					t.Fatalf("未知 action 不应命中，得到 %q", got)
				}
				return
			}
			if !ok || got != tc.want {
				t.Fatalf("期望 %q，得到 %q (ok=%v)", tc.want, got, ok)
			}
			// 端到端一致：PreToolUse 的结论必须与规则判定的结论相同（bypass 也拦得住）。
			hook := &agentHooks{
				run: &domain.Run{PermissionMode: "bypass", ChatType: "p2p"},
				spec: &dsl.AgentSpec{
					Guardrails: dsl.AgentGuardrails{DefaultPermissionMode: "bypass", ApprovalRules: tc.rules},
				},
			}
			dec := hook.PreToolUse(context.Background(), dsl.HCToolCall{ID: "c1", Name: tc.tool})
			wantDecision := map[string]string{"deny": dsl.HookDeny, "require_approval": dsl.HookRequireApproval}[tc.want]
			if dec.Decision != wantDecision {
				t.Fatalf("PreToolUse 决策应为 %s，得到 %+v", wantDecision, dec)
			}
		})
	}
}

// 只读判定以「工具声明语义」为准：MCP 显式 readOnlyHint=true 的工具在 plan/default 都要放行；
// 声明为写（或无 annotations）的 MCP 工具仍必须被 plan 拦、default 要求审批。
func TestPreToolUseAllowsReadOnlyMCPInPlanMode(t *testing.T) {
	meta := map[string]dsl.HarnessToolSchema{
		"mcp:demo.get":  {Name: "mcp:demo.get", ReadOnly: true, Untrusted: true},
		"mcp:demo.send": {Name: "mcp:demo.send", Write: true, Untrusted: true},
	}
	cases := []struct {
		name, mode, tool, want string
	}{
		{"plan 放行只读 MCP", "plan", "mcp:demo.get", dsl.HookAllow},
		{"default 放行只读 MCP", "default", "mcp:demo.get", dsl.HookAllow},
		{"plan 拦写 MCP", "plan", "mcp:demo.send", dsl.HookDeny},
		{"default 写 MCP 要审批", "default", "mcp:demo.send", dsl.HookRequireApproval},
	}
	for _, tc := range cases {
		h := &agentHooks{
			run:  &domain.Run{PermissionMode: tc.mode, ChatType: "p2p"},
			spec: &dsl.AgentSpec{Guardrails: dsl.AgentGuardrails{DefaultPermissionMode: tc.mode}},
			meta: meta,
		}
		if got := h.PreToolUse(context.Background(), dsl.HCToolCall{Name: tc.tool}); got.Decision != tc.want {
			t.Fatalf("%s: want %s got %s（%s）", tc.name, tc.want, got.Decision, got.Reason)
		}
	}
	// 兜底：未声明的老内置工具仍走名字表（now 只读、memory.remember 写）。
	h := &agentHooks{run: &domain.Run{PermissionMode: "plan", ChatType: "p2p"},
		spec: &dsl.AgentSpec{Guardrails: dsl.AgentGuardrails{DefaultPermissionMode: "plan"}}, meta: meta}
	if got := h.PreToolUse(context.Background(), dsl.HCToolCall{Name: "now"}); got.Decision != dsl.HookAllow {
		t.Fatalf("未声明但内置只读的工具应放行: %+v", got)
	}
	if got := h.PreToolUse(context.Background(), dsl.HCToolCall{Name: "memory.remember"}); got.Decision != dsl.HookDeny {
		t.Fatalf("未声明的写工具在 plan 下仍应拒绝: %+v", got)
	}
}
