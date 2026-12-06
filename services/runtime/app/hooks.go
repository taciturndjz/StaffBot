package app

import (
	"context"
	"strings"

	"staffbot/contracts/dsl"
	"staffbot/kit/idgen"
	"staffbot/services/runtime/domain"
)

// agentHooks 是 5 大生命周期切点在 runtime 的实现：
//
//	BeforeRun   已在外层完成（system prompt 装配 = 身份 / 环境 / 长期记忆）。
//	BeforeModel 上下文压缩（token 预算感知，fail-open）。
//	PreToolUse  fail-closed 权限门（四档 permission_mode + approval_rules）。
//	PostToolUse 超 16KB 输出首尾保留截断。
//	OnStop      收口校验：工具连续报错且回答过短时打回重试（最多 max_retries 次）。
type agentHooks struct {
	svc     *Service
	run     *domain.Run
	spec    *dsl.AgentSpec
	sink    *eventSink
	convKey string
	// aggressive 由 recoverOverflow 临时置位：它表示「这次必须压得更狠」（L2 溢出自愈）。
	aggressive bool
	// meta 是本次装配的工具声明（ReadOnly/Write 的语义事实源）：
	// 只读判定必须先看它，否则 MCP 里显式声明的 readOnlyHint 会被内置名字表误判成写工具。
	meta map[string]dsl.HarnessToolSchema
}

// isReadOnly 判定工具是否只读：声明语义优先，未声明才回落到内置名字表。
func (h *agentHooks) isReadOnly(name string) bool {
	if t, ok := h.meta[name]; ok {
		return t.ReadOnly && !t.Write
	}
	return readOnlyTool(name)
}

func (h *agentHooks) BeforeRun(context.Context, *dsl.HarnessState) error { return nil }

func (h *agentHooks) BeforeModel(ctx context.Context, st *dsl.HarnessState) error {
	if h.spec == nil || !h.spec.Memory.AutoCompact {
		return nil
	}
	threshold := h.spec.Memory.CompactThresholdTokens
	if threshold <= 0 {
		threshold = dsl.DefaultCompactThresholdTokens
	}
	window := h.spec.Memory.WindowTurns
	if window <= 0 {
		window = 6
	}
	if h.aggressive {
		// L2 溢出自愈：窗口减半，逼出更多「可压缩的旧历史」。
		if window > 1 {
			window /= 2
		}
		threshold = 0 // 强制走压缩，而不是「预算内只截断」
	}
	system, old, recent := dsl.SplitHistory(st.Messages, window)
	if len(old) == 0 {
		// L1 微压缩：一整轮都没得切（对话很短但工具输出很大）时，把旧 tool 正文换成占位。
		if dsl.EstimateTokens(st.Messages) > threshold {
			h.microCompact(st, 4)
		}
		return nil
	}
	// 预算内：只做窗口截断（零成本），不做摘要。
	if dsl.EstimateTokens(st.Messages) <= threshold {
		st.Messages = append(append([]dsl.HCMessage{}, system...), recent...)
		h.sink.emit("run.agent.trimmed", map[string]any{"dropped": len(old)})
		return nil
	}
	// 摘要前先做一次零成本微压缩：能省下的 token 不必让模型付费重写。
	h.microCompact(st, 2)
	summary, ok := h.svc.compactMessages(ctx, h.run, h.spec.Model.Route, dsl.RenderForSummary(old))
	if !ok {
		// fail-open：压缩失败退回滑动截断，绝不让主对话卡住。
		// degraded 必须同时落「状态」而不只是事件：终态卡片读的是 run.succeeded.degraded。
		st.Degraded = true
		st.Messages = append(append([]dsl.HCMessage{}, system...), recent...)
		h.sink.emit("run.agent.compacted", map[string]any{"degraded": true, "dropped": len(old)})
		return nil
	}
	next := append([]dsl.HCMessage{}, system...)
	next = append(next, dsl.HCMessage{Role: "system", Content: "【历史会话自动压缩摘要（供参考）】\n" + summary})
	next = append(next, recent...)
	dropped := len(st.Messages) - len(next)
	st.Messages = next
	h.persistSummary(ctx, summary, countUserMessages(old))
	h.sink.emit("run.agent.compacted", map[string]any{"degraded": false, "dropped": dropped, "chars": len(summary)})
	return nil
}

// countUserMessages 把「被压缩的消息」换算成「轮数」。
func countUserMessages(msgs []dsl.HCMessage) int {
	n := 0
	for _, m := range msgs {
		if m.Role == "user" {
			n++
		}
	}
	return n
}

// persistSummary 把摘要写回 rt.conversation.summary（跨轮复用 + 控制台可查）。
// 写失败只 WARN：压缩已经生效，落库失败不能让主对话失败。
func (h *agentHooks) persistSummary(ctx context.Context, summary string, compactedNow int) {
	if h.convKey == "" || h.svc.Store == nil {
		return
	}
	prev, id := int64(0), ""
	if conv, err := h.svc.Store.GetConversationSummary(ctx, h.run.TenantID, h.run.EmployeeID, h.convKey); err == nil && conv != nil {
		prev, id = conv.CompactedTurns, conv.ID
	}
	if id == "" {
		id = idgen.New()
	}
	if err := h.svc.Store.SaveConversationSummary(ctx, &domain.ConversationSummary{
		ID: id, TenantID: h.run.TenantID, EmployeeID: h.run.EmployeeID, ConversationKey: h.convKey,
		Summary: summary, CompactedTurns: prev + int64(compactedNow),
	}); err != nil {
		h.svc.Log.Warn("save harness summary failed", "run", h.run.ID, "err", err)
	}
}

func (h *agentHooks) PreToolUse(_ context.Context, call dsl.HCToolCall) dsl.HookDecision {
	mode := pick(h.run.PermissionMode, h.spec.Guardrails.DefaultPermissionMode, "default")
	// 只读工具（知识检索 / 时间 / 计划 / 追问）任何模式都放行：plan 是「不许写」，不是「不许想」。
	if h.isReadOnly(call.Name) {
		return dsl.HookDecision{Decision: dsl.HookAllow}
	}
	// 显式规则优先于模式默认（更严格的一方生效）。
	if action, ok := matchApprovalRule(h.spec.Guardrails.ApprovalRules, call.Name); ok {
		switch action {
		case "deny":
			return dsl.HookDecision{Decision: dsl.HookDeny, Reason: "该工具被 Agent 的审批规则禁用"}
		case "require_approval":
			return dsl.HookDecision{Decision: dsl.HookRequireApproval, Reason: "该工具按 Agent 审批规则需要人工确认"}
		}
	}
	switch mode {
	case "plan":
		return dsl.HookDecision{Decision: dsl.HookDeny, Reason: "plan 模式不执行写操作"}
	case "bypass", "accept_edits":
		return dsl.HookDecision{Decision: dsl.HookAllow}
	}
	return dsl.HookDecision{Decision: dsl.HookRequireApproval, Reason: "default 模式：写操作需要人工确认"}
}

func (h *agentHooks) PostToolUse(_ context.Context, _ dsl.HCToolCall, output string, _ bool) string {
	return dsl.TruncateToolOutput(output, dsl.ToolOutputLimit)
}

func (h *agentHooks) OnStop(_ context.Context, st *dsl.HarnessState) dsl.HookDecision {
	// 收口校验：最后一条工具结果报错、而回答短得像敷衍 → 打回一次让模型修正。
	lastErr := false
	for i := len(st.Messages) - 1; i >= 0; i-- {
		if st.Messages[i].Role == "tool" {
			lastErr = strings.HasPrefix(st.Messages[i].Content, "工具返回错误：")
			break
		}
	}
	if lastErr && len([]rune(st.FinalText)) < 20 {
		return dsl.HookDecision{Decision: dsl.HookRetry, Reason: "上一次工具调用失败，但没有给出可执行的结论或替代方案"}
	}
	// 计划还挂着 in_progress 就收口：要么把状态更新掉，要么说清为什么没做完。
	// 只看状态一致性（客观），不评判回答质量（主观）。
	for _, it := range st.Todo {
		if it.Status == "in_progress" {
			return dsl.HookDecision{Decision: dsl.HookRetry,
				Reason: "计划里还有 in_progress 的事项（" + it.Content + "），请先用 todo_write 更新状态，或说明未完成的原因"}
		}
	}
	return dsl.HookDecision{Decision: dsl.HookAllow}
}

// microCompact 是 L1：零 LLM 成本地把旧 tool 正文换成占位（配对不拆，见 dsl.MicroCompactToolResults）。
func (h *agentHooks) microCompact(st *dsl.HarnessState, keepRecentTools int) {
	msgs, saved := dsl.MicroCompactToolResults(st.Messages, keepRecentTools)
	if saved <= 0 {
		return
	}
	st.Messages = msgs
	h.sink.emit("run.agent.micro_compacted", map[string]any{"saved_tokens": saved, "kept_tools": keepRecentTools})
}

// recoverOverflow 是 L2：上游报「上下文超限」时收缩一次并让 harness 重试本步。
// 返回 false 表示「压不动了」（再重试也是同一个错），由 harness 如实失败。
func (h *agentHooks) recoverOverflow(ctx context.Context, st *dsl.HarnessState) bool {
	before := dsl.EstimateTokens(st.Messages)
	// 先跑一遍 BeforeModel（aggressive：窗口减半 + 强制压缩），再做「所有旧 tool 正文→占位」兜底。
	h.aggressive = true
	err := h.BeforeModel(ctx, st)
	h.aggressive = false
	if err == nil {
		h.microCompact(st, 1)
	}
	after := dsl.EstimateTokens(st.Messages)
	if after >= before {
		return false
	}
	// 事件由 harness 统一发（它知道本次 Run 的第几步被重试），这里只负责「压得动」。
	return true
}

// readOnlyTools 是「允许瞬态自动重试 + plan 模式放行」的只读工具集（名字已归一化）。
// 写工具（fs.write / fs.edit / shell.exec / memory.*）**永不入此表**：
// 一次「超时」不代表没生效，盲目重放等于把副作用做两遍。
var readOnlyTools = map[string]bool{
	"now": true, "knowledgesearch": true, "todowrite": true, "sysaskuser": true, "toolsearch": true,
	"fsread": true, "fsglob": true, "fsgrep": true,
}

func readOnlyTool(name string) bool {
	return readOnlyTools[strings.NewReplacer(".", "", ":", "", "_", "").Replace(strings.ToLower(name))]
}

// matchApprovalRule 在所有「匹配」的规则里取最严格的一条：deny > require_approval > allow。
// 不以顺序取胜是安全底线——`* → require_approval` 写在前面时，
// 后面的 `memory.* → deny` 必须仍然生效（否则一份文件的书写顺序就是一条越权路径）。
// 同级严格度下优先精确匹配（`memory.remember`）再前缀通配（`memory.*`）。
func matchApprovalRule(rules []dsl.ApprovalRule, tool string) (string, bool) {
	best, bestRank, bestExact := "", -1, false
	for _, r := range rules {
		if !matchToolPattern(r.ToolPattern, tool) {
			continue
		}
		rank := approvalStrictness(r.Action)
		if rank < 0 {
			continue
		}
		exact := !strings.HasSuffix(strings.TrimSpace(r.ToolPattern), "*")
		if rank > bestRank || (rank == bestRank && exact && !bestExact) {
			best, bestRank, bestExact = r.Action, rank, exact
		}
	}
	if bestRank < 0 {
		return "", false
	}
	return best, true
}

// approvalStrictness 把 action 映射成严格度（越大越严）；未知 action 直接忽略。
func approvalStrictness(action string) int {
	switch action {
	case "deny":
		return 2
	case "require_approval":
		return 1
	case "allow":
		return 0
	}
	return -1
}

func matchToolPattern(pattern, tool string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(tool, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == tool
}
