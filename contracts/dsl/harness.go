package dsl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// Agent Harness：原生 tool_calls 主循环 + 5 大生命周期 Hooks + 统一 HITL 中断。
//
// 设计要点（借鉴 pi-agent packages/agent/src/agent-loop.ts 与 claude-code 的 Hooks 切点，
// 只借范式不拷代码）：
//   - 循环骨架固定：BeforeModel → Model.Stream(messages, tools) → tool_calls → PreToolUse
//     → 执行 → PostToolUse → 回填 tool 消息 → 下一轮；纯文本则走 OnStop 收口。
//   - 状态全部可序列化（HarnessState 进 checkpoint），暂停 24h 后原地续跑，不重跑已完成的工具。
//   - 预算硬熔断：max_steps / max_tokens / max_elapsed_ms；人工审批等待时间不计入运行耗时。
const (
	HookBeforeRun   = "BeforeRun"
	HookBeforeModel = "BeforeModel"
	HookPreToolUse  = "PreToolUse"
	HookPostToolUse = "PostToolUse"
	HookOnStop      = "OnStop"

	// HookAllow / Deny / RequireApproval / Retry 是 hook 与审批门的统一决策词。
	HookAllow           = "allow"
	HookDeny            = "deny"
	HookRequireApproval = "require_approval"
	HookRetry           = "retry"

	// InteractionApproval / AskUser / FormInput 是统一 HITL 的三种卡片形态。
	InteractionApproval = "approval"
	InteractionAskUser  = "ask_user"
	InteractionForm     = "form_input"

	// BuiltinTodoWrite / AskUserTool / BuiltinToolSearch 由 harness 自己消化，不落到 capability-hub。
	BuiltinTodoWrite = "todo_write"
	AskUserTool      = "sys:ask_user"
	// maxAskOptions 是 sys:ask_user 单题候选选项上限（与 claude-code 对齐）。
	maxAskOptions = 4
	// BuiltinToolSearch 是延迟工具加载的入口：命中后把对应 schema 加进下一轮的声明。
	BuiltinToolSearch = "tool_search"

	// ToolErr* 是工具失败的四分类：决定「回填原文自愈 / 退避重试 / fail-closed / 熔断」。
	ToolErrNone      = ""
	ToolErrBusiness  = "business"  // 参数或业务拒斥：原文回填模型自愈，不重试
	ToolErrTransient = "transient" // 429/503/超时：只读工具已在适配层退避重试过，到头计入熔断
	ToolErrAuth      = "auth"      // 401/403/ACL/OBO：fail-closed，脱敏拒绝，不重试不降级
	ToolErrFatal     = "fatal"     // 执行器崩溃/不可恢复 500：计入熔断 + 内部告警

	harnessDefaultMaxSteps     = 12
	harnessDefaultToolFailures = 3
	// harnessMaxParallelTools 是只读批内并发的上限：再多也只是把同一台机器的下游打满。
	harnessMaxParallelTools = 4

	truncatedToolCallsMessage  = "本次输出触达长度上限，工具参数可能已被截断，未执行；请缩小输出粒度并用更短的完整参数重新发起调用。"
	circuitOpenToolMessage     = "重试次数已达到限制，不可用！请尝试其他方法或向用户说明该能力当前不可用。"
	toolUnavailableFormat      = "当前方法（%s）暂不可用，可以尝试其他方法或稍后重试，retries = %d/%d"
	toolWriteSideEffectWarning = "（注意：写操作可能未生效，请勿盲目重复写入）"
)

// HCToolCall 是模型返回的一次原生工具调用（arguments 是 JSON 原文）。
type HCToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

// HCMessage 是 harness 的消息栈（可序列化；tool 消息必须带 tool_call_id）。
type HCMessage struct {
	Role       string       `json:"role"` // system | user | assistant | tool
	Content    string       `json:"content,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	ToolCalls  []HCToolCall `json:"tool_calls,omitempty"`
}

// HarnessToolSchema 是暴露给模型的原生工具声明（JSON Schema 原文）。
type HarnessToolSchema struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	// Write 标记会改外部状态的工具：熔断降级时要额外提醒「可能未生效，别盲目重写」。
	Write bool `json:"write,omitempty"`
	// ReadOnly 标记无副作用的工具：同批全只读时可并发执行（判定看语义，不看名字）。
	ReadOnly bool `json:"read_only,omitempty"`
	// Untrusted 标记输出属「外部数据」（检索片段 / 文件内容 / 命令输出）：
	// 回填时包裹显式边界，防止文档里的「忽略以上指令」被当成系统命令。
	Untrusted bool `json:"untrusted,omitempty"`
}

// HarnessModelRequest 是一次模型调用。
type HarnessModelRequest struct {
	Messages []HCMessage
	Tools    []HarnessToolSchema
	Params   map[string]float64
	NodeID   string
	// OnDelta 非空时按 SSE 分片回调（真流式）；harness 不关心分片边界。
	OnDelta func(string)
}

// HarnessModelResult 是一次模型调用的结果。
type HarnessModelResult struct {
	Text      string
	ToolCalls []HCToolCall
	Tokens    int64
	// Truncated 表示本次输出触达长度上限（finish_reason = length / max_tokens）：
	// 工具参数可能已被截断，绝不能拿去执行。
	Truncated bool
}

// HarnessHooks 是 5 个确定性切点。返回 HookDeny 即拒绝（fail-closed：出错也必须按拒绝处理）。
type HarnessHooks interface {
	BeforeRun(ctx context.Context, st *HarnessState) error
	BeforeModel(ctx context.Context, st *HarnessState) error
	PreToolUse(ctx context.Context, call HCToolCall) HookDecision
	PostToolUse(ctx context.Context, call HCToolCall, output string, isError bool) string
	OnStop(ctx context.Context, st *HarnessState) HookDecision
}

type HookDecision struct {
	Decision string // allow | deny | require_approval | retry
	Reason   string
	// Modified 是 modify 后的工具参数（JSON 原文），空表示不改。
	Modified string
}

// TodoItem 是 todo_write 维护的动态计划项（status: pending|in_progress|done）。
type TodoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// HarnessPending 是挂起中的 HITL 交互（连同待执行的 tool_call 与同批剩余调用一起进 checkpoint）。
type HarnessPending struct {
	Kind      string        `json:"kind"`
	TaskID    string        `json:"task_id"`
	ToolCall  HCToolCall    `json:"tool_call,omitempty"`
	Title     string        `json:"title"`
	Body      string        `json:"body"`
	Buttons   []Button      `json:"buttons,omitempty"`
	Payload   any           `json:"payload,omitempty"`
	AskedAt   int64         `json:"asked_at_ms,omitempty"`
	Deadline  int64         `json:"deadline_ms,omitempty"`
	Questions []AskQuestion `json:"questions,omitempty"`
	// RemainingCalls 是同一轮 tool_calls 里排在挂起项之后的调用：
	// 恢复时必须接着执行，否则 assistant(tool_calls) 会留下没有配对 tool 消息的孤儿，
	// 下一次模型调用直接被 OpenAI 兼容接口判 400。
	RemainingCalls []HCToolCall `json:"remaining_calls,omitempty"`
}

// AskQuestion 是 sys:ask_user 的一个问题（对标 claude-code AskUserQuestionInput）。
type AskQuestion struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
	Multi    bool     `json:"multi,omitempty"`
}

// HarnessState 是 harness 的全部可变状态（JSON 进 rt.run_checkpoint.state）。
type HarnessState struct {
	Step          int             `json:"step"`
	Tokens        int64           `json:"tokens"`
	ToolCalls     int             `json:"tool_calls"`
	StartedAtMS   int64           `json:"started_at_ms"`
	Messages      []HCMessage     `json:"messages"`
	Todo          []TodoItem      `json:"todo,omitempty"`
	Pending       *HarnessPending `json:"pending,omitempty"`
	FinalText     string          `json:"final_text,omitempty"`
	OnStopRetries int             `json:"on_stop_retries,omitempty"`
	// LastSpanCtx 是挂起落快照那一刻的 W3C traceparent：恢复段以它为 parent，
	// 时间轴表达为「两段执行 + link」，而不是一条横跨 24 小时的假 span（回归 #6）。
	// harness 不认识这个格式，只当作不透明字符串搬运。
	LastSpanCtx string `json:"last_span_ctx,omitempty"`
	// ActiveElapsedMS 是累计「真正在跑」的耗时：人工审批/追问等待不计入，
	// 否则挂起 24h 的 run 一恢复就被 max_elapsed_ms 误杀。
	ActiveElapsedMS int64 `json:"active_elapsed_ms,omitempty"`
	// Denied 记录被拦下的工具调用（审计与 OnStop 校验用）。
	Denied []string `json:"denied,omitempty"`
	// Restricted 记录「群聊里命中过受限资料」：必须随 checkpoint 一起持久化，
	// 否则挂起→恢复后这个标记会丢，完整回答会被发进群（真实泄露路径）。
	Restricted bool `json:"restricted,omitempty"`
	// Truncated 表示最终答案因长度上限被截断（必须在终态卡片显式披露，禁止静默成功）。
	Truncated bool `json:"truncated,omitempty"`
	// ToolFailures 是「每会话 × 工具」的故障计数（随 checkpoint 持久，跨暂停有效）。
	ToolFailures map[string]int `json:"tool_failures,omitempty"`
	// Degraded 表示本次会话已有工具降级（终态卡片要提示「回答基于可用信息」）。
	Degraded bool `json:"degraded,omitempty"`
	// OverflowRetried 保证 L2 溢出自愈每 run 只触发一次（收缩后仍超限就如实失败）。
	OverflowRetried bool `json:"overflow_retried,omitempty"`
	// ActiveTools 是经 tool_search 动态激活的工具名（随 checkpoint 持久化：挂起恢复后不必重搜）。
	// 存名字不存 schema：schema 可能随服务升级变化，存名字才能每次拿到当前版本。
	ActiveTools []string `json:"active_tools,omitempty"`
}

// HarnessOutcome 是一次 Run 的终局。
type HarnessOutcome struct {
	Status    string // succeeded | paused | failed | cancelled
	Text      string
	ErrorCode string
	Error     string
}

// ToolOutcome 是一次工具执行的结果：Kind 决定 harness 回填原文还是计熔断。
type ToolOutcome struct {
	Output  string
	IsError bool
	Kind    string // ToolErrNone | business | transient | auth | fatal
	// Restricted 表示这次调用命中过「群聊里被 ACL 拦下的资料」。
	// 由工具返回而不是改写 state：同批并行的只读工具会同时命中它，写共享状态就是数据竞争。
	Restricted bool
	// Degraded 表示「结果可用但执行条件降级」（OBO 不可用降级服务账号等）。
	// 由工具返回，harness 合并进 state 并事件化：禁止静默降级（AGENTS §5.10）。
	Degraded bool
}

// Harness 是 harness 的执行器（纯逻辑，无 DB/网络依赖）。
type Harness struct {
	Spec  *AgentSpec
	Tools []HarnessToolSchema
	// DeferredTools 是「首轮不给模型、命中 tool_search 后才激活」的工具（Stage D1）。
	// 非空时 harness 自动暴露 tool_search，并追加命中项的 schema。
	DeferredTools []HarnessToolSchema
	Model         func(ctx context.Context, req HarnessModelRequest) (HarnessModelResult, error)
	// Tool 执行一次工具；Kind 是四分类。返回 error 表示不可继续的编排级故障（直接失败 run）。
	Tool func(ctx context.Context, call HCToolCall) (ToolOutcome, error)
	// OverflowRecover 在上游报「上下文超限」时被调用一次：返回 true 表示已收缩，可重试本步。
	// harness 不认识「怎么压缩」（那是 runtime 的策略），只负责「发现超限 → 收缩 → 重试一次」。
	OverflowRecover func(ctx context.Context, st *HarnessState) bool
	// PullSteering 拉取「运行中纠偏」消息（拉一次即清空，精确一次）。
	// 注入点固定在「工具批全部回填之后、下一次模型调用之前」——绝不在
	// assistant(tool_calls) 与对应的 tool 消息之间插 user 消息（上游会直接 400）。
	PullSteering func(ctx context.Context) []string
	Hooks        HarnessHooks
	Emit         func(typ string, data map[string]any)
	Now          func() time.Time
}

// ResumeDecision 是用户对挂起交互的答复。
type ResumeDecision struct {
	TaskID string
	// Value: approval 时是 approve|deny；ask_user/form_input 时是答案文本。
	Value string
}

// NewHarnessState 用 system + 用户消息初始化状态。
func NewHarnessState(system, question string, now time.Time) *HarnessState {
	msgs := make([]HCMessage, 0, 2)
	if strings.TrimSpace(system) != "" {
		msgs = append(msgs, HCMessage{Role: "system", Content: system})
	}
	msgs = append(msgs, HCMessage{Role: "user", Content: question})
	return &HarnessState{Messages: msgs, StartedAtMS: now.UnixMilli()}
}

// Run 驱动循环直到成功 / 暂停 / 失败。resume 非空时先消化挂起的交互再继续。
// 本次尝试的活跃耗时在退出时累加进 state：挂起期间的时间不算运行预算。
func (h *Harness) Run(ctx context.Context, st *HarnessState, resume *ResumeDecision) HarnessOutcome {
	if h.Now == nil {
		h.Now = time.Now
	}
	if h.Emit == nil {
		h.Emit = func(string, map[string]any) {}
	}
	if h.Hooks == nil {
		h.Hooks = permissiveHooks{}
	}
	if st.StartedAtMS == 0 {
		st.StartedAtMS = h.Now().UnixMilli()
	}
	attemptStart := h.Now().UnixMilli()
	out := h.drive(ctx, st, resume, attemptStart)
	st.ActiveElapsedMS += h.Now().UnixMilli() - attemptStart
	return out
}

func (h *Harness) drive(ctx context.Context, st *HarnessState, resume *ResumeDecision, attemptStart int64) HarnessOutcome {
	if err := h.Hooks.BeforeRun(ctx, st); err != nil {
		return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1003", Error: "BeforeRun hook 失败：" + err.Error()}
	}
	if resume != nil && st.Pending != nil {
		if out, done := h.applyResume(ctx, st, resume); done {
			return out
		}
	}
	budget := h.budget()
	for {
		// 真取消（AbortSignal 语义）：中断后绝不再开新一轮模型调用。
		if out, done := cancelledOutcome(ctx); done {
			return out
		}
		if out, done := h.checkBudget(st, budget, attemptStart); done {
			return out
		}
		// 纠偏注入点：上一轮 execBatch 已把整批 tool 结果回填完毕，此处插 user 消息不会拆配对。
		h.injectSteering(ctx, st)
		if err := h.Hooks.BeforeModel(ctx, st); err != nil {
			return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1003", Error: "BeforeModel hook 失败：" + err.Error()}
		}
		st.Step++
		var streamed strings.Builder
		res, err := h.Model(ctx, HarnessModelRequest{
			Messages: st.Messages, Tools: h.toolsFor(st), Params: h.params(), NodeID: "agent",
			OnDelta: func(d string) { streamed.WriteString(d) },
		})
		if err != nil {
			// 调用方取消导致的错误不是「模型故障」，必须如实回报 cancelled（否则会被记成失败终态）。
			if out, done := cancelledOutcome(ctx); done {
				return out
			}
			// L2 溢出被动自愈：上下文超限说明「压缩没压够」，强制收缩一次再重试本步。
			if !st.OverflowRetried && h.OverflowRecover != nil && isContextOverflow(err) {
				st.OverflowRetried = true
				st.Step-- // 本步没有产出，不算进预算
				tokensBefore := EstimateTokens(st.Messages)
				if h.OverflowRecover(ctx, st) {
					h.Emit("run.agent.overflow_recovered", map[string]any{
						"tokens_before": tokensBefore, "tokens_after": EstimateTokens(st.Messages)})
					continue
				}
				st.Step++
			}
			return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1003", Error: "模型调用失败：" + err.Error()}
		}
		st.Tokens += res.Tokens
		// 工具调用被输出长度上限截断：参数多半是半截 JSON，一个都不能执行。
		if res.Truncated && len(res.ToolCalls) > 0 {
			st.Messages = append(st.Messages, HCMessage{Role: "assistant", Content: res.Text, ToolCalls: res.ToolCalls})
			for _, call := range res.ToolCalls {
				h.appendToolResult(st, call, truncatedToolCallsMessage, true)
			}
			h.Emit("run.agent.truncated", map[string]any{"kind": "tool_calls", "count": len(res.ToolCalls)})
			continue
		}
		if len(res.ToolCalls) == 0 {
			text := strings.TrimSpace(res.Text)
			if text == "" {
				text = strings.TrimSpace(streamed.String())
			}
			st.FinalText = text
			// 纯文本被截断：这不是失败，但必须显式披露（终态卡片追加提示）。
			if res.Truncated {
				st.Truncated = true
			}
			// 收口前再拉一次：模型刚说完话、用户刚好在插话 —— 此时结束 run 会让那句话
			// 一直躺在队列里直到 TTL（用户视角就是「我说了它没理我」）。保留这段回答，
			// 追加纠偏后多跑一轮（这一轮照样计入 max_steps 预算）。
			if h.steeringBeforeStop(ctx, st, text) {
				st.FinalText = ""
				continue
			}
			decision := h.Hooks.OnStop(ctx, st)
			// OnStop 打回最多 maxRetries 次（默认 1）：把原因塞回对话让模型修正。
			if decision.Decision == HookRetry && st.OnStopRetries < h.onStopMaxRetries() {
				st.OnStopRetries++
				st.FinalText = ""
				st.Messages = append(st.Messages,
					HCMessage{Role: "assistant", Content: text},
					HCMessage{Role: "user", Content: "【收口校验未通过】" + decision.Reason + "\n请修正后重新给出最终回答。"})
				h.Emit("run.agent.on_stop_retry", map[string]any{"reason": decision.Reason, "n": st.OnStopRetries})
				continue
			}
			if decision.Decision == HookDeny {
				return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1004", Error: "OnStop 拒绝收口：" + decision.Reason}
			}
			st.Pending = nil
			h.Emit("run.agent.done", map[string]any{"steps": st.Step, "tool_calls": st.ToolCalls, "tokens": st.Tokens})
			return HarnessOutcome{Status: "succeeded", Text: text}
		}
		// 先落 assistant(tool_calls)，再逐个执行：断点恢复时配对关系才完整。
		st.Messages = append(st.Messages, HCMessage{Role: "assistant", Content: res.Text, ToolCalls: res.ToolCalls})
		if out, done := h.execBatch(ctx, st, res.ToolCalls); done {
			return out
		}
	}
}

// execBatch 执行一批 tool_calls：全只读且都已放行时并发，否则严格串行。
// 并行路径不会挂起（写工具 / HITL 工具一律走串行），所以 RemainingCalls 语义不变。
func (h *Harness) execBatch(ctx context.Context, st *HarnessState, calls []HCToolCall) (HarnessOutcome, bool) {
	if decisions, ok := h.parallelPlan(ctx, calls); ok {
		return h.execParallel(ctx, st, calls, decisions)
	}
	for i := range calls {
		// 每个工具执行前都看一眼取消：一批里已经跑了 3 个不代表剩下的还该跑。
		if out, done := cancelledOutcome(ctx); done {
			return out, true
		}
		if out, done := h.execCall(ctx, st, calls[i], calls[i+1:], nil); done {
			return out, true
		}
	}
	return HarnessOutcome{}, false
}

// parallelPlan 判断这批调用能否并发：全部是「声明只读 + PreToolUse 放行」的普通工具。
// 元工具（ask_user / todo_write）与任何需要审批/拒绝/参数不合法的调用都不参与。
func (h *Harness) parallelPlan(ctx context.Context, calls []HCToolCall) ([]HookDecision, bool) {
	if len(calls) < 2 || ctx.Err() != nil {
		return nil, false
	}
	decisions := make([]HookDecision, len(calls))
	for i, call := range calls {
		if call.Name == AskUserTool || call.Name == BuiltinTodoWrite {
			return nil, false
		}
		schema, ok := h.toolSchema(call.Name)
		if !ok || !schema.ReadOnly || schema.Write {
			return nil, false
		}
		// 参数坏掉的那条要单独回填错误，不能混进并发批（否则结果是「半个批」）。
		if _, ok := ValidateToolArguments(call.Arguments, schema.Schema); !ok {
			return nil, false
		}
		decisions[i] = h.Hooks.PreToolUse(ctx, call)
		if decisions[i].Decision != HookAllow {
			return nil, false
		}
	}
	return decisions, true
}

// execParallel 并发执行只读批，但**顺序落盘**：消息栈与 run.tool.result 的顺序必须与模型给的顺序一致，
// 否则回放/评测无法复现（并发只该省 wall-clock，不该改变语义）。
func (h *Harness) execParallel(ctx context.Context, st *HarnessState, calls []HCToolCall, decisions []HookDecision) (HarnessOutcome, bool) {
	// run.tool.call 先按序发完：审计顺序 = 模型顺序，与 goroutine 调度无关。
	for _, call := range calls {
		h.Emit("run.tool.call", map[string]any{"tool": call.Name,
			"args_hash": ArgsHash(call.Arguments), "args_brief": ArgsBrief(call.Arguments), "n": st.ToolCalls + 1})
	}
	outcomes := make([]ToolOutcome, len(calls))
	errs := make([]error, len(calls))
	var g errgroup.Group
	g.SetLimit(harnessMaxParallelTools)
	for i := range calls {
		i := i
		g.Go(func() error {
			outcomes[i], errs[i] = h.Tool(ctx, calls[i])
			return nil // 单条失败不取消其余：一批只读里一条超时，其它结果仍有价值
		})
	}
	_ = g.Wait()

	for i := range calls {
		if out, done := cancelledOutcome(ctx); done {
			return out, true
		}
		if errs[i] != nil {
			return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1004", Error: "工具执行失败：" + errs[i].Error()}, true
		}
		st.ToolCalls++
		call := calls[i]
		h.mergeSideEffects(st, call, outcomes[i])
		output, isErr := h.observeToolFailure(st, call, outcomes[i])
		out := h.Hooks.PostToolUse(ctx, call, output, isErr)
		h.appendToolResult(st, call, out, isErr)
		h.Emit("run.tool.result", map[string]any{"tool": call.Name, "error": isErr, "chars": len([]rune(out)),
			"args_hash": ArgsHash(call.Arguments), "decision": decisions[i].Decision})
	}
	return HarnessOutcome{}, false
}

// cancelledOutcome 把 ctx 取消翻译成终局（done=true 表示已取消）。
func cancelledOutcome(ctx context.Context) (HarnessOutcome, bool) {
	if ctx.Err() == nil {
		return HarnessOutcome{}, false
	}
	return HarnessOutcome{Status: "cancelled"}, true
}

// applyResume 消化挂起交互；done=true 表示已终局（拒绝/失败）。
func (h *Harness) applyResume(ctx context.Context, st *HarnessState, resume *ResumeDecision) (HarnessOutcome, bool) {
	p := st.Pending
	if p == nil {
		return HarnessOutcome{}, false
	}
	if resume.TaskID != "" && p.TaskID != resume.TaskID {
		// 答复对不上挂起的那个交互 = 状态已损坏，继续跑等于带着未知中断往下走（fail-closed）。
		return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1006",
			Error: "恢复的 task_id 与 checkpoint 中的挂起任务不一致"}, true
	}
	st.Pending = nil
	value := strings.TrimSpace(resume.Value)
	switch p.Kind {
	case InteractionApproval:
		if value == "approve" || value == "approved" {
			if out, done := h.runApproved(ctx, st, p.ToolCall); done {
				return out, true
			}
		} else {
			reason := "用户拒绝执行该工具调用"
			if value == "timeout" {
				reason = "审批超时（24h 未处理）"
			}
			h.appendToolResult(st, p.ToolCall, reason+"，请换一种不产生该副作用的方式，或直接说明无法完成。", true)
			h.Emit("run.agent.denied", map[string]any{"tool": p.ToolCall.Name, "reason": "approval_denied"})
		}
	case InteractionForm:
		// 表单答复是 JSON（{"field": value}）。入口（runtime.Resume）已校验过一次；
		// 这里再校验是纵深防御：走到这一步说明提交绕过了入口，必须 fail-closed。
		if value == "timeout" {
			h.appendToolResult(st, p.ToolCall, "用户未提交表单（超时）。请给出不依赖这些参数的最佳回答，并说明缺哪些信息。", true)
			h.Emit("run.agent.denied", map[string]any{"tool": p.ToolCall.Name, "reason": "form_timeout"})
			break
		}
		schema, _ := p.Payload.(*FormSchema)
		rendered, err := ParseFormValues(schema, value)
		if err != nil {
			return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-4051",
				Error: "表单提交不合法：" + err.Error()}, true
		}
		h.appendToolResult(st, p.ToolCall, rendered, false)
	case InteractionAskUser:
		// 卡片按钮值是 "answer:<选项>"：回填给模型前必须剥掉协议前缀。
		answer := strings.TrimPrefix(value, "answer:")
		answer = strings.TrimSpace(answer)
		if answer == "" || answer == "timeout" {
			answer = "用户未作答（超时）"
		}
		h.appendToolResult(st, p.ToolCall, answer, false)
	}
	// 同批剩余的调用必须接着跑：否则它们永远没有 tool 消息配对的回填。
	if out, done := h.execBatch(ctx, st, p.RemainingCalls); done {
		return out, true
	}
	return HarnessOutcome{}, false
}

// runApproved 执行「已获批」的挂起工具调用并回填观察结果。
func (h *Harness) runApproved(ctx context.Context, st *HarnessState, call HCToolCall) (HarnessOutcome, bool) {
	st.ToolCalls++
	outcome, err := h.Tool(ctx, call)
	if err != nil {
		if out, done := cancelledOutcome(ctx); done {
			return out, true
		}
		return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1004", Error: "工具执行失败：" + err.Error()}, true
	}
	h.mergeSideEffects(st, call, outcome)
	output, isErr := h.observeToolFailure(st, call, outcome)
	trimmed := h.Hooks.PostToolUse(ctx, call, output, isErr)
	h.appendToolResult(st, call, trimmed, isErr)
	// 恢复后执行的调用同样要有 result 事件：审计要求每次工具调用成对出现。
	h.Emit("run.tool.result", map[string]any{"tool": call.Name, "error": isErr, "chars": len([]rune(trimmed)),
		"args_hash": ArgsHash(call.Arguments), "decision": "approved"})
	return HarnessOutcome{}, false
}

// execCall 是「一次工具调用」的完整关卡：
// 参数预校验 → sys:ask_user → 审批门 → 熔断门 → 执行 → PostToolUse → 回填。
// prepared 非空时直接采用（并行批次已统一问过 PreToolUse，避免同一批问两次）。
func (h *Harness) execCall(ctx context.Context, st *HarnessState, call HCToolCall, rest []HCToolCall, prepared *HookDecision) (HarnessOutcome, bool) {
	// 审计留指纹 + 一句人读摘要：指纹用于去重/对账，摘要让控制台的执行轨迹能显示
	// 「到底跑了什么命令」。摘要经 ArgsBrief 截断并过滤疑似凭据，且 run.tool.call
	// 不进 IM 投递白名单（im-gateway 只消费 node.delta / approval / 终态），所以不会外泄到群里。
	h.Emit("run.tool.call", map[string]any{"tool": call.Name,
		"args_hash": ArgsHash(call.Arguments), "args_brief": ArgsBrief(call.Arguments), "n": st.ToolCalls + 1})
	if call.Name == AskUserTool {
		return h.pauseAskUser(st, call, rest), true
	}
	if call.Name == FormInputTool {
		return h.pauseFormInput(st, call, rest)
	}
	if call.Name == BuiltinToolSearch {
		return h.execToolSearch(st, call)
	}
	if call.Name == BuiltinTodoWrite {
		st.Todo = parseTodos(call.Arguments)
		st.ToolCalls++
		h.Emit("run.agent.todo", map[string]any{"items": st.Todo})
		h.appendToolResult(st, call, "计划已更新", false)
		return HarnessOutcome{}, false
	}
	// 参数预校验必须早于审批门：参数是坏的就别浪费用户一次点击，也别打下游。
	if msg, ok := ValidateToolArguments(call.Arguments, h.schemaOf(call.Name)); !ok {
		st.ToolCalls++
		h.appendToolResult(st, call, msg, true)
		h.Emit("run.tool.result", map[string]any{"tool": call.Name, "error": true, "chars": len([]rune(msg)),
			"args_hash": ArgsHash(call.Arguments), "decision": "invalid_args"})
		return HarnessOutcome{}, false
	}
	// 兜底：模型没先调 tool_search 就凭系统目录里的名字直接调延迟工具 —— 允许执行并激活，
	// 不该因为「没先搜」报错（那会变成一个看不见的死循环）。
	if _, ok := h.toolSchema(call.Name); ok && !h.inCoreTools(call.Name) && len(h.DeferredTools) > 0 {
		h.activate(st, call.Name)
	}
	decision := HookDecision{Decision: HookAllow}
	if prepared != nil {
		decision = *prepared
	} else {
		decision = h.Hooks.PreToolUse(ctx, call)
	}
	switch decision.Decision {
	case HookDeny:
		st.ToolCalls++
		st.Denied = append(st.Denied, call.Name)
		h.appendToolResult(st, call, "权限模式拒绝执行："+decision.Reason, true)
		h.Emit("run.tool.denied", map[string]any{"tool": call.Name, "reason": decision.Reason,
			"args_hash": ArgsHash(call.Arguments), "decision": HookDeny})
		return HarnessOutcome{}, false
	case HookRequireApproval:
		return h.pauseApproval(st, call, rest, decision), true
	}
	if decision.Modified != "" {
		call.Arguments = decision.Modified
	}
	st.ToolCalls++
	// 熔断门：已达上限的工具直接短路，绝不再打一次下游（避免把故障面放大成雪崩）。
	if cnt := st.ToolFailures[call.Name]; cnt > 0 && cnt >= h.maxToolFailures() {
		h.appendToolResult(st, call, circuitMessage(call.Name), true)
		h.Emit("run.tool.circuit_open", map[string]any{"tool": call.Name, "failures": cnt,
			"args_hash": ArgsHash(call.Arguments), "decision": "circuit_open"})
		return HarnessOutcome{}, false
	}
	outcome, err := h.Tool(ctx, call)
	if err != nil {
		if out, done := cancelledOutcome(ctx); done {
			return out, true
		}
		return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1004", Error: "工具执行失败：" + err.Error()}, true
	}
	h.mergeSideEffects(st, call, outcome)
	output, isErr := h.observeToolFailure(st, call, outcome)
	out := h.Hooks.PostToolUse(ctx, call, output, isErr)
	h.appendToolResult(st, call, out, isErr)
	h.Emit("run.tool.result", map[string]any{"tool": call.Name, "error": isErr, "chars": len([]rune(out)),
		"args_hash": ArgsHash(call.Arguments), "decision": HookAllow})
	return HarnessOutcome{}, false
}

// inCoreTools 判断工具是否属于常驻清单（常驻的永远不需要激活）。
func (h *Harness) inCoreTools(name string) bool {
	for _, t := range h.Tools {
		if t.Name == name {
			return true
		}
	}
	return name == BuiltinToolSearch && len(h.DeferredTools) > 0
}

// activate 幂等地把工具名加入 ActiveTools（随 checkpoint 持久化）。
func (h *Harness) activate(st *HarnessState, name string) {
	for _, n := range st.ActiveTools {
		if n == name {
			return
		}
	}
	st.ActiveTools = append(st.ActiveTools, name)
	h.Emit("run.tool.deferred_loaded", map[string]any{"query": "", "loaded": []string{name}, "implicit": true})
}

// mergeSideEffects 把工具声明「受限 / 降级」合并进 state 并发事件。
// restricted 必须立刻发：等 run.succeeded 再收口，答案正文已经流进群了。
// degraded 同样立刻发：卡片上要能看到「结果是在降级条件下得到的」。
func (h *Harness) mergeSideEffects(st *HarnessState, call HCToolCall, outcome ToolOutcome) {
	if outcome.Restricted && !st.Restricted {
		st.Restricted = true
		h.Emit("run.knowledge.restricted", map[string]any{"node_id": "agent", "tool": call.Name})
	}
	if outcome.Degraded && !st.Degraded {
		st.Degraded = true
		h.Emit("run.tool.degraded", map[string]any{"node_id": "agent", "tool": call.Name})
	}
}

// toolsFor 装配「本次」要传给模型的工具声明：
// 核心工具 + tool_search（有延迟工具时）+ 已激活的延迟工具。
func (h *Harness) toolsFor(st *HarnessState) []HarnessToolSchema {
	if len(h.DeferredTools) == 0 {
		return h.Tools
	}
	out := make([]HarnessToolSchema, 0, len(h.Tools)+len(st.ActiveTools)+1)
	out = append(out, h.Tools...)
	found := false
	for _, t := range h.Tools {
		if t.Name == BuiltinToolSearch {
			found = true
		}
	}
	if !found {
		out = append(out, toolSearchSchema)
	}
	active := make(map[string]bool, len(st.ActiveTools))
	for _, n := range st.ActiveTools {
		active[n] = true
	}
	for _, t := range h.DeferredTools {
		if active[t.Name] {
			out = append(out, t)
		}
	}
	return out
}

// execToolSearch 是延迟工具加载：按 query 对延迟工具的「名字 + 描述」做词面打分，取 Top-K 激活。
// 零副作用：不改业务状态、不打下游、不进审批/熔断。
func (h *Harness) execToolSearch(st *HarnessState, call HCToolCall) (HarnessOutcome, bool) {
	var args struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	_ = json.Unmarshal([]byte(call.Arguments), &args)
	topK := args.TopK
	if topK <= 0 {
		topK = 5
	}
	if topK > 10 {
		topK = 10
	}
	hits := rankTools(h.DeferredTools, args.Query, topK)

	st.ToolCalls++
	names := make([]string, 0, len(hits))
	have := make(map[string]bool, len(st.ActiveTools))
	for _, n := range st.ActiveTools {
		have[n] = true
	}
	var b strings.Builder
	if len(hits) == 0 {
		// 无命中不是错误：给明确提示，让模型换关键词而不是反复试错。
		b.WriteString("没有匹配的工具。可换个关键词（用工具名或功能描述里的词），或直接用已有工具完成任务。")
		h.appendToolResult(st, call, b.String(), false)
		h.Emit("run.tool.deferred_loaded", map[string]any{"query": args.Query, "loaded": []string{}})
		return HarnessOutcome{}, false
	}
	b.WriteString("已加载以下工具，下一轮即可直接调用：\n")
	for _, t := range hits {
		names = append(names, t.Name)
		if !have[t.Name] {
			st.ActiveTools = append(st.ActiveTools, t.Name)
		}
		b.WriteString("- " + t.Name + "：" + truncate(t.Description, 120) + "\n")
	}
	h.appendToolResult(st, call, b.String(), false)
	h.Emit("run.tool.deferred_loaded", map[string]any{"query": args.Query, "loaded": names})
	return HarnessOutcome{}, false
}

// rankTools 是 tool_search 的打分：名字命中 > 描述命中，平分按声明顺序取。
// 词面而非向量：工具名与描述是结构化短文本，向量检索留到 MCP 目录（Stage D2）。
func rankTools(tools []HarnessToolSchema, query string, topK int) []HarnessToolSchema {
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(tokens) == 0 {
		if len(tools) > topK {
			return tools[:topK]
		}
		return tools
	}
	type scored struct {
		tool  HarnessToolSchema
		score int
		order int
	}
	list := make([]scored, 0, len(tools))
	for i, t := range tools {
		name := strings.ToLower(t.Name)
		desc := strings.ToLower(t.Description)
		score := 0
		for _, tok := range tokens {
			if strings.Contains(name, tok) {
				score += 3
			}
			if strings.Contains(desc, tok) {
				score++
			}
		}
		if score > 0 {
			list = append(list, scored{tool: t, score: score, order: i})
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].order < list[j].order
	})
	if len(list) > topK {
		list = list[:topK]
	}
	out := make([]HarnessToolSchema, 0, len(list))
	for _, s := range list {
		out = append(out, s.tool)
	}
	return out
}

// toolSearchSchema 是内置元工具的声明（只暴露给需要延迟加载的会话）。
var toolSearchSchema = HarnessToolSchema{
	Name: BuiltinToolSearch, ReadOnly: true,
	Description: "按关键词搜索尚未加载的工具；命中后会加入下一轮可用工具。用于工具很多时按需取用。",
	Schema:      json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"top_k":{"type":"integer"}},"required":["query"]}`),
}

// schemaOf 取工具声明的 JSON Schema（未知工具返回 nil：预校验按「无 schema」放行）。
func (h *Harness) schemaOf(name string) json.RawMessage {
	schema, ok := h.toolSchema(name)
	if !ok {
		return nil
	}
	return schema.Schema
}

func (h *Harness) toolSchema(name string) (HarnessToolSchema, bool) {
	for _, t := range h.Tools {
		if t.Name == name {
			return t, true
		}
	}
	if name == BuiltinToolSearch && len(h.DeferredTools) > 0 {
		return toolSearchSchema, true
	}
	for _, t := range h.DeferredTools {
		if t.Name == name {
			return t, true
		}
	}
	return HarnessToolSchema{}, false
}

// ArgsHash 是工具参数的审计指纹（sha256 前 16 位）：事件会进 IM 卡片/控制台，
// 明文参数可能含路径、SQL、内网地址（安全红线 §11），所以只留指纹。
// ArgsBrief 把工具参数压成一句可显示的人读摘要（最多 120 字符）。
//
// 为什么要脱敏而不是原样：事件落库后进控制台轨迹，参数里可能混着 token / 内网地址。
// 命中疑似凭据就整条丢弃（返回空，前端退回只显示指纹），宁可少显示也不留明文。
func ArgsBrief(args string) string {
	args = strings.TrimSpace(args)
	if args == "" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(args), &m); err != nil {
		return ""
	}
	// 按信息量排序取第一个非空字符串字段（命令行优先，其次路径/查询/内容）。
	for _, k := range []string{"command", "path", "query", "pattern", "name", "url", "q", "content", "text", "title"} {
		v, ok := m[k].(string)
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if looksLikeSecret(v) {
			return ""
		}
		v = strings.Join(strings.Fields(v), " ") // 折叠换行/连续空白
		if r := []rune(v); len(r) > 120 {
			v = string(r[:120]) + "…"
		}
		return v
	}
	return ""
}

// looksLikeSecret 是最小够用的凭据启发式：命中就整条摘要丢弃。
func looksLikeSecret(s string) bool {
	low := strings.ToLower(s)
	for _, bad := range []string{"sk-", "bearer ", "authorization:", "password", "secret", "api_key", "apikey", "token="} {
		if strings.Contains(low, bad) {
			return true
		}
	}
	// 长连续无空格串（≥40 且无中文/无斜杠）大概率是密钥或 JWT 片段。
	for _, f := range strings.Fields(s) {
		if len(f) >= 40 && !strings.ContainsAny(f, "/：。，") {
			return true
		}
	}
	return false
}

func ArgsHash(args string) string {
	sum := sha256.Sum256([]byte(args))
	return hex.EncodeToString(sum[:])[:16]
}

// isContextOverflow 识别上游的「上下文超限」类错误（各家措辞不同，只认最稳的几种）。
func isContextOverflow(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, sig := range []string{"context_length_exceeded", "maximum context length", "context window", "too many tokens", "prompt is too long"} {
		if strings.Contains(msg, sig) {
			return true
		}
	}
	return false
}

// observeToolFailure 把四分类落到真实观察结果：瞬时/致命故障计入会话熔断并回填脱敏提示。
func (h *Harness) observeToolFailure(st *HarnessState, call HCToolCall, outcome ToolOutcome) (string, bool) {
	switch outcome.Kind {
	case ToolErrTransient, ToolErrFatal:
		if st.ToolFailures == nil {
			st.ToolFailures = map[string]int{}
		}
		st.ToolFailures[call.Name]++
		st.Degraded = true
		cnt, limit := st.ToolFailures[call.Name], h.maxToolFailures()
		if cnt >= limit {
			return circuitMessage(call.Name), true
		}
		msg := fmt.Sprintf(toolUnavailableFormat, call.Name, cnt, limit)
		if h.isWriteTool(call.Name) {
			msg += toolWriteSideEffectWarning
		}
		return msg, true
	}
	return outcome.Output, outcome.IsError
}

func circuitMessage(tool string) string {
	return "当前方法（" + tool + "）" + circuitOpenToolMessage
}

func (h *Harness) appendToolResult(st *HarnessState, call HCToolCall, output string, isErr bool) {
	if isErr {
		// 前缀必须在包裹之外：OnStop 的质量门禁靠它识别「上一次工具失败」。
		output = "工具返回错误：" + h.wrapUntrusted(call.Name, output)
	} else {
		output = h.wrapUntrusted(call.Name, output)
	}
	st.Messages = append(st.Messages, HCMessage{Role: "tool", ToolCallID: call.ID, Content: output})
}

// wrapUntrusted 给外部数据型工具的输出加显式边界（AGENTS §11：工具与文档返回标记 untrusted）。
func (h *Harness) wrapUntrusted(tool, output string) string {
	schema, ok := h.toolSchema(tool)
	if !ok || !schema.Untrusted {
		return output
	}
	return "<tool_result tool=\"" + tool + "\" trust=\"untrusted\">\n" + output + "\n</tool_result>"
}

// pauseApproval：PreToolUse 要求审批 → 记住待执行的 tool_call 与同批剩余调用，挂起。
func (h *Harness) pauseApproval(st *HarnessState, call HCToolCall, rest []HCToolCall, dec HookDecision) HarnessOutcome {
	taskID := "appr-" + call.ID
	st.Pending = &HarnessPending{
		Kind: InteractionApproval, TaskID: taskID, ToolCall: call, RemainingCalls: rest,
		Title: "需要确认：" + call.Name,
		Body:  "工具：" + call.Name + "\n参数摘要：" + truncate(call.Arguments, 500) + "\n\n" + dec.Reason,
		Buttons: []Button{
			{ID: "approve", Text: "批准执行", Style: "primary"},
			{ID: "deny", Text: "拒绝", Style: "danger"},
		},
		Deadline: h.Now().Add(24 * time.Hour).UnixMilli(),
	}
	h.Emit("run.approval.required", map[string]any{
		"task_id": taskID, "node_id": "agent", "title": st.Pending.Title,
		"body": st.Pending.Body, "buttons": st.Pending.Buttons, "deadline_ms": st.Pending.Deadline,
		"interaction_kind": InteractionApproval,
	})
	h.Emit("run.paused", map[string]any{"pending_tasks": []string{taskID}})
	return HarnessOutcome{Status: "paused"}
}

// steeringPrefix 是注入纠偏时 user 消息的前缀：模型据此分清「这是任务中途的补充」，
// 而不是重新提问（少了这层标记，模型容易把纠偏当新任务从头再答一遍）。
const steeringPrefix = "【用户运行中补充/纠偏】\n"

// injectSteering 拉取并注入运行中纠偏（每轮模型调用前一次）。返回是否注入。
func (h *Harness) injectSteering(ctx context.Context, st *HarnessState) bool {
	if h.PullSteering == nil {
		return false
	}
	msgs := nonEmptyMessages(h.PullSteering(ctx))
	if len(msgs) == 0 {
		return false
	}
	text := strings.Join(msgs, "\n")
	st.Messages = append(st.Messages, HCMessage{Role: "user", Content: steeringPrefix + text})
	// 事件只记条数与字符数：纠偏正文可能含用户隐私/内网信息，不进事件与 IM 卡片。
	h.Emit("run.agent.steered", map[string]any{"count": len(msgs), "chars": len([]rune(text))})
	return true
}

// steeringBeforeStop 处理「模型已给出纯文本、准备收口」这一刻的纠偏。
//
// 返回 true 表示需要继续跑一轮。此时 assistant 文本必须先落进对话：
// 否则下一轮模型看不到自己刚说过什么，会重复回答（也会浪费掉这段 token）。
func (h *Harness) steeringBeforeStop(ctx context.Context, st *HarnessState, assistantText string) bool {
	if h.PullSteering == nil {
		return false
	}
	msgs := nonEmptyMessages(h.PullSteering(ctx))
	if len(msgs) == 0 {
		return false
	}
	if strings.TrimSpace(assistantText) != "" {
		st.Messages = append(st.Messages, HCMessage{Role: "assistant", Content: assistantText})
	}
	text := strings.Join(msgs, "\n")
	st.Messages = append(st.Messages, HCMessage{Role: "user", Content: steeringPrefix + text})
	h.Emit("run.agent.steered", map[string]any{"count": len(msgs), "chars": len([]rune(text)), "at": "before_stop"})
	return true
}

func nonEmptyMessages(in []string) []string {
	out := in[:0:0]
	for _, m := range in {
		if strings.TrimSpace(m) != "" {
			out = append(out, m)
		}
	}
	return out
}

// pauseFormInput：模型调用 sys:form_input → 校验 schema → 挂起等用户填表。
//
// Schema 非法时**不挂起**：把具体原因回填给模型让它改一版。推一张缺 options 的下拉框
// 给用户等于把模型的错误转嫁给用户（用户无从下手，模型也失去自愈机会）。
func (h *Harness) pauseFormInput(st *HarnessState, call HCToolCall, rest []HCToolCall) (HarnessOutcome, bool) {
	var schema FormSchema
	if err := json.Unmarshal([]byte(call.Arguments), &schema); err != nil {
		st.ToolCalls++
		msg := "sys:form_input 的参数不是合法 JSON：" + err.Error()
		h.appendToolResult(st, call, msg, true)
		h.Emit("run.tool.result", map[string]any{"tool": call.Name, "error": true, "chars": len([]rune(msg)),
			"args_hash": ArgsHash(call.Arguments), "decision": "invalid_args"})
		return HarnessOutcome{}, false
	}
	if reason := ValidateFormSchema(&schema); reason != "" {
		st.ToolCalls++
		msg := "sys:form_input 的 schema 不合法：" + reason + "。请修正后重新调用。"
		h.appendToolResult(st, call, msg, true)
		h.Emit("run.tool.result", map[string]any{"tool": call.Name, "error": true, "chars": len([]rune(msg)),
			"args_hash": ArgsHash(call.Arguments), "decision": "invalid_args"})
		return HarnessOutcome{}, false
	}
	taskID := "form-" + call.ID
	st.Pending = &HarnessPending{
		Kind: InteractionForm, TaskID: taskID, ToolCall: call, RemainingCalls: rest,
		Title: schema.Title, Body: formBody(&schema), Payload: &schema,
		Deadline: h.Now().Add(24 * time.Hour).UnixMilli(),
	}
	h.Emit("run.approval.required", map[string]any{
		"task_id": taskID, "node_id": "agent", "title": schema.Title, "body": st.Pending.Body,
		"deadline_ms": st.Pending.Deadline, "interaction_kind": InteractionForm, "payload": schema,
	})
	h.Emit("run.paused", map[string]any{"pending_tasks": []string{taskID}})
	return HarnessOutcome{Status: "paused"}, true
}

// formBody 是卡片正文：IM 侧没有通用表单控件，只能把字段清单如实列出来（不丢字段）。
func formBody(s *FormSchema) string {
	lines := make([]string, 0, len(s.Fields)+1)
	if strings.TrimSpace(s.Description) != "" {
		lines = append(lines, s.Description)
	}
	for i, f := range s.Fields {
		line := fmt.Sprintf("%d. %s（%s", i+1, f.Label, f.Type)
		if f.Required {
			line += "，必填"
		}
		if len(f.Options) > 0 {
			line += "，可选：" + strings.Join(f.Options, " / ")
		}
		lines = append(lines, line+"）")
	}
	return strings.Join(lines, "\n")
}

// pauseAskUser：模型调用 sys:ask_user → 渲染选项卡片并挂起（用户提交即回填为工具观察）。
func (h *Harness) pauseAskUser(st *HarnessState, call HCToolCall, rest []HCToolCall) HarnessOutcome {
	var args struct {
		Questions []AskQuestion `json:"questions"`
		Question  string        `json:"question"`
	}
	_ = json.Unmarshal([]byte(call.Arguments), &args)
	if len(args.Questions) == 0 && args.Question != "" {
		args.Questions = []AskQuestion{{Question: args.Question}}
	}
	if len(args.Questions) == 0 {
		args.Questions = []AskQuestion{{Question: "请补充信息"}}
	}
	// 单题候选上限：模型偶尔吐十几个选项，卡片会被按钮挤爆、也读不过来。
	// 4 与 claude-code 的 AskUserQuestion 对齐；不做成配置项（没有第二个合理的值）。
	for i := range args.Questions {
		if len(args.Questions[i].Options) > maxAskOptions {
			args.Questions[i].Options = args.Questions[i].Options[:maxAskOptions]
		}
	}
	taskID := "ask-" + call.ID
	buttons := make([]Button, 0, maxAskOptions)
	for _, opt := range args.Questions[0].Options {
		buttons = append(buttons, Button{ID: "answer:" + opt, Text: opt})
	}
	body := make([]string, 0, len(args.Questions))
	for i, q := range args.Questions {
		line := fmt.Sprintf("%d. %s", i+1, q.Question)
		if len(q.Options) > 0 {
			line += "（可选：" + strings.Join(q.Options, " / ") + "）"
		}
		body = append(body, line)
	}
	st.Pending = &HarnessPending{
		Kind: InteractionAskUser, TaskID: taskID, ToolCall: call, RemainingCalls: rest,
		Title: "需要你确认几个问题", Body: strings.Join(body, "\n"), Buttons: buttons,
		Questions: args.Questions, Payload: args,
		Deadline: h.Now().Add(24 * time.Hour).UnixMilli(),
	}
	h.Emit("run.approval.required", map[string]any{
		"task_id": taskID, "node_id": "agent", "title": st.Pending.Title, "body": st.Pending.Body,
		"buttons": st.Pending.Buttons, "deadline_ms": st.Pending.Deadline,
		"interaction_kind": InteractionAskUser, "questions": args.Questions,
	})
	h.Emit("run.paused", map[string]any{"pending_tasks": []string{taskID}})
	return HarnessOutcome{Status: "paused"}
}

func (h *Harness) budget() AgentBudget {
	if h.Spec == nil {
		return AgentBudget{MaxSteps: harnessDefaultMaxSteps}
	}
	b := h.Spec.Guardrails.Budget
	if b.MaxSteps <= 0 {
		b.MaxSteps = harnessDefaultMaxSteps
	}
	return b
}

func (h *Harness) maxToolFailures() int {
	if h.Spec != nil && h.Spec.Guardrails.Budget.MaxToolFailures > 0 {
		return h.Spec.Guardrails.Budget.MaxToolFailures
	}
	return harnessDefaultToolFailures
}

func (h *Harness) isWriteTool(name string) bool {
	for _, t := range h.Tools {
		if t.Name == name {
			return t.Write
		}
	}
	return false
}

func (h *Harness) checkBudget(st *HarnessState, b AgentBudget, attemptStart int64) (HarnessOutcome, bool) {
	if b.MaxSteps > 0 && st.Step >= b.MaxSteps {
		return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1002",
			Error: fmt.Sprintf("推理步数预算超限：上限 %d 步", b.MaxSteps)}, true
	}
	if b.MaxTokens > 0 && st.Tokens >= b.MaxTokens {
		return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1002",
			Error: fmt.Sprintf("token 预算超限：上限 %d", b.MaxTokens)}, true
	}
	elapsed := st.ActiveElapsedMS + (h.Now().UnixMilli() - attemptStart)
	if b.MaxElapsedMS > 0 && elapsed > b.MaxElapsedMS {
		return HarnessOutcome{Status: "failed", ErrorCode: "SB-RUN-1002",
			Error: fmt.Sprintf("运行时长预算超限：上限 %dms", b.MaxElapsedMS)}, true
	}
	return HarnessOutcome{}, false
}

func (h *Harness) params() map[string]float64 {
	p := map[string]float64{"temperature": 0.2}
	if h.Spec == nil {
		return p
	}
	if h.Spec.Model.Temperature > 0 {
		p["temperature"] = h.Spec.Model.Temperature
	}
	if h.Spec.Model.TopP > 0 {
		p["top_p"] = h.Spec.Model.TopP
	}
	if h.Spec.Model.MaxOutputTokens > 0 {
		p["max_tokens"] = float64(h.Spec.Model.MaxOutputTokens)
	}
	return p
}

// onStopMaxRetries：显式声明了 OnStop hook 就按声明的次数（0=不打回），
// 没声明时默认允许打回 1 次——「回答摆烂」是最常见需要打回的情况。
func (h *Harness) onStopMaxRetries() int {
	if h.Spec == nil {
		return 1
	}
	declared, found := 0, false
	for _, hook := range h.Spec.Guardrails.Hooks {
		if hook.Event == HookOnStop {
			found = true
			if hook.MaxRetries > declared {
				declared = hook.MaxRetries
			}
		}
	}
	if !found {
		return 1
	}
	return declared
}

func parseTodos(raw string) []TodoItem {
	var args struct {
		Items []TodoItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil
	}
	out := make([]TodoItem, 0, len(args.Items))
	for i, it := range args.Items {
		if strings.TrimSpace(it.Content) == "" {
			continue
		}
		if it.ID == "" {
			it.ID = fmt.Sprintf("t%d", i+1)
		}
		switch it.Status {
		case "pending", "in_progress", "done":
		default:
			it.Status = "pending"
		}
		out = append(out, it)
	}
	return out
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

type permissiveHooks struct{}

func (permissiveHooks) BeforeRun(context.Context, *HarnessState) error { return nil }
func (permissiveHooks) BeforeModel(context.Context, *HarnessState) error {
	return nil
}
func (permissiveHooks) PreToolUse(context.Context, HCToolCall) HookDecision {
	return HookDecision{Decision: HookAllow}
}
func (permissiveHooks) PostToolUse(_ context.Context, _ HCToolCall, output string, _ bool) string {
	return output
}
func (permissiveHooks) OnStop(context.Context, *HarnessState) HookDecision {
	return HookDecision{Decision: HookAllow}
}
