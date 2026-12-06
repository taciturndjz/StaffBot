package app

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
)

// 工具错误的四分类与重试策略（对齐 pi-agent / claude-code 的错误分层）：
//
//	business  参数/业务拒斥      → 原文回填模型自愈，不重试
//	transient 429/503/超时       → 只读幂等工具退避重试 2 次（200ms / 600ms）
//	auth      401/403/ACL/OBO    → fail-closed：不重试、不降级，脱敏拒绝
//	fatal     执行器崩溃/5xx     → 计入熔断 + 后台告警，回填脱敏提示
//
// 写工具（memory.* 以及未来的 fs.write / shell.exec）永不自动重试：
// 一次「超时」不代表没生效，盲目重放等于把副作用做两遍。

const (
	toolRetryFirst  = 200 * time.Millisecond
	toolRetrySecond = 600 * time.Millisecond
)

// runTool 是工具执行的唯一入口：执行 → 分类 → 只读瞬态重试 → 边界脱敏。
func (s *Service) runTool(ctx context.Context, run *domain.Run, spec *dsl.AgentSpec, call dsl.HCToolCall,
	_ *dsl.HarnessState, sink *eventSink, meta map[string]dsl.HarnessToolSchema) dsl.ToolOutcome {
	delays := []time.Duration{toolRetryFirst, toolRetrySecond}
	attempts := 1
	// 只读判定看声明（MCP 的 readOnlyHint 要能生效），未声明才回落内置名字表。
	readonly := readOnlyTool(call.Name)
	if t, ok := meta[call.Name]; ok {
		readonly = t.ReadOnly && !t.Write
	}
	if readonly {
		attempts += len(delays)
	}
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				// 调用方已取消：不再打下游，按瞬态上报（由熔断器决定后续）。
				return dsl.ToolOutcome{Kind: dsl.ToolErrTransient}
			case <-time.After(delays[attempt-1]):
			}
			s.Log.Warn("read-only tool transient retry", "run", run.ID, "tool", call.Name,
				"attempt", attempt+1, "err", err)
		}
		out, isErr, restricted, degraded, callErr := s.agentTool(ctx, run, spec, call)
		if callErr == nil {
			return dsl.ToolOutcome{Output: out, IsError: isErr, Restricted: restricted, Degraded: degraded}
		}
		err = callErr
		if classifyToolError(err) != dsl.ToolErrTransient {
			return s.toolFailureOutcome(run, call, err, sink)
		}
	}
	return s.toolFailureOutcome(run, call, err, sink)
}

// toolFaultError 是「工具层已经给出分类」的错误（capability-hub 的 error_kind 透传）。
// 有了它就不用再猜：沙箱说 transient 就是 transient，说 auth 就是 auth。
type toolFaultError struct {
	kind string
	msg  string
}

func (e *toolFaultError) Error() string { return e.msg }

// classifyToolError 把执行错误映射成四分类（判定只看状态码与可识别的传输错误）。
func classifyToolError(err error) string {
	if err == nil {
		return dsl.ToolErrNone
	}
	var fe *toolFaultError
	if errors.As(err, &fe) {
		return fe.kind
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return dsl.ToolErrTransient
	}
	var se interface{ GRPCStatus() *status.Status }
	if errors.As(err, &se) {
		switch se.GRPCStatus().Code() {
		case codes.Unauthenticated, codes.PermissionDenied:
			return dsl.ToolErrAuth
		case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
			return dsl.ToolErrTransient
		case codes.InvalidArgument, codes.FailedPrecondition, codes.NotFound, codes.AlreadyExists:
			return dsl.ToolErrBusiness
		default:
			return dsl.ToolErrFatal
		}
	}
	// 非 gRPC 的上游（HTTP 客户端 / 本地执行器）：只认明确的限流与超时特征。
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "429"), strings.Contains(msg, "503"),
		strings.Contains(msg, "unavailable"), strings.Contains(msg, "timeout"),
		strings.Contains(msg, "deadline exceeded"):
		return dsl.ToolErrTransient
	}
	return dsl.ToolErrFatal
}

// toolFailureOutcome 是失败收口：日志留原文，回到模型/卡片的一律是脱敏文案。
func (s *Service) toolFailureOutcome(run *domain.Run, call dsl.HCToolCall, err error, sink *eventSink) dsl.ToolOutcome {
	kind := classifyToolError(err)
	switch kind {
	case dsl.ToolErrBusiness:
		// 参数/业务拒斥：原文交回模型自愈（不进熔断、不重试）。
		return dsl.ToolOutcome{Output: err.Error(), IsError: true, Kind: dsl.ToolErrBusiness}
	case dsl.ToolErrAuth:
		s.Log.Warn("tool auth denied (fail-closed)", "run", run.ID, "tool", call.Name, "err", err)
		return dsl.ToolOutcome{
			Output:  "该操作未通过权限校验（或授权已失效），已拒绝执行；请改用有权限的方式，或请管理员为 Agent 开通授权。",
			IsError: true, Kind: dsl.ToolErrAuth,
		}
	case dsl.ToolErrTransient:
		s.Log.Warn("tool transient failure", "run", run.ID, "tool", call.Name, "err", err)
		return dsl.ToolOutcome{Kind: dsl.ToolErrTransient}
	default:
		// 执行器崩溃 / 不可恢复 5xx：必须留内部告警事件（卡片上只显示脱敏话术）。
		s.Log.Error("tool fatal failure", "run", run.ID, "tool", call.Name, "err", err)
		if sink != nil {
			sink.emit("run.tool.fault", map[string]any{"tool": call.Name, "node_id": "agent"})
		}
		return dsl.ToolOutcome{Kind: dsl.ToolErrFatal}
	}
}

// 模型瞬态故障的退避序列（在首个 delta 之前才允许重试）。
var modelRetryDelays = []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}

// callWithTransientRetry 对「还没吐出任何 delta」的瞬态失败做指数退避重试。
// 为什么不重试已有 delta 的调用：那些文本已经推给 IM 了，重放会把同一句话说两遍。
// noDelta 由调用方注入（它才知道流式缓冲状态）；onRetry 只用于日志。
func callWithTransientRetry(ctx context.Context, call func() (dsl.LLMResult, error),
	noDelta func() bool, onRetry func(attempt int, wait time.Duration, err error)) (dsl.LLMResult, error) {
	var (
		res dsl.LLMResult
		err error
	)
	for attempt := 0; ; attempt++ {
		res, err = call()
		if err == nil {
			return res, nil
		}
		if attempt >= len(modelRetryDelays) || !noDelta() || !isTransientModelError(err) {
			return res, err
		}
		wait := modelRetryDelays[attempt]
		if onRetry != nil {
			onRetry(attempt+1, wait, err)
		}
		select {
		case <-ctx.Done():
			// 取消优先于重试：用户点了停止就不该再打一次上游。
			return res, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// isTransientModelError 只认「重试有意义」的传输/限流类错误，鉴权与参数错误绝不重试。
func isTransientModelError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var se interface{ GRPCStatus() *status.Status }
	if errors.As(err, &se) {
		switch se.GRPCStatus().Code() {
		case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
			return true
		default:
			return false
		}
	}
	msg := strings.ToLower(err.Error())
	for _, sig := range []string{"429", "503", "502", "504", "unavailable", "timeout", "eof", "connection reset"} {
		if strings.Contains(msg, sig) {
			return true
		}
	}
	return false
}
