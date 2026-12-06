package app

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"staffbot/kit/otelkit"
	"staffbot/services/runtime/domain"
)

// TraceStepLimit 是一次 trace 视图最多返回的步骤数：再多人也看不过来，
// 而且是逐条过脱敏器的（上限就是成本上限）。
const TraceStepLimit = 500

// TraceStep 是轨迹视图的一行（与 proto TraceStep 对齐，字段一一对应）。
type TraceStep struct {
	Seq         int64
	Type        string
	Label       string
	StartedAtMS int64
	DurationMS  int64
	Tokens      int64
	Tool        string
	ArgsHash    string
	Decision    string
	Degraded    bool
	Truncated   bool
	Detail      string
}

// RunTrace 是一次 run 的结构化轨迹（控制台透视台的数据源）。
type RunTrace struct {
	RunID           string
	TenantID        string
	TraceID         string
	LinkedSpanCtx   string
	Status          string
	TotalDurationMS int64
	TotalTokens     int64
	Steps           []TraceStep
	Truncated       bool
}

// GetRunTrace 把 run + 事件流聚合成时间轴。
//
// 聚合在 runtime 侧做而不是控制面：cp 不跨 schema 读 rt.run_event（AGENTS §5.2），
// 而「哪些事件算一步」的知识属于引擎（它才知道 compaction/steering/tool 的语义）。
// 出口统一过 otelkit.RedactAny —— trace 面板是最容易被贴进工单/聊天的地方。
func (s *Service) GetRunTrace(ctx context.Context, tenantID, runID string) (*RunTrace, error) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	// 跨租户一律按不存在处理（不泄露存在性）。
	if tenantID != "" && run.TenantID != tenantID {
		return nil, domain.ErrNotFound
	}
	events, err := s.Store.ListEvents(ctx, runID, 0)
	if err != nil {
		return nil, err
	}
	return buildRunTrace(run, events, s.Now), nil
}

// buildRunTrace 是纯函数（便于离线单测）：run + 事件 → 时间轴。
func buildRunTrace(run *domain.Run, events []domain.Event, now func() time.Time) *RunTrace {
	tr := &RunTrace{
		RunID: run.ID, TenantID: run.TenantID, TraceID: run.TraceID,
		LinkedSpanCtx: run.LinkedSpanCtx, Status: string(run.Status),
	}
	sorted := append([]domain.Event{}, events...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Seq < sorted[j].Seq })
	if len(sorted) > TraceStepLimit {
		tr.Truncated = true
		sorted = sorted[:TraceStepLimit]
	}
	for i, e := range sorted {
		var data map[string]any
		_ = json.Unmarshal(e.Data, &data)
		step := TraceStep{Seq: e.Seq, Type: e.Type, StartedAtMS: e.OccurredAtMS,
			Label: traceLabel(e.Type, data)}
		switch e.Type {
		case "run.tool.result":
			step.Tool = traceStr(data, "tool")
			step.ArgsHash = traceStr(data, "args_hash")
			step.Decision = traceStr(data, "decision")
			step.Degraded = traceBool(data, "degraded")
			step.Truncated = traceBool(data, "truncated")
		case "run.tool.degraded":
			step.Tool = traceStr(data, "tool")
			step.Degraded = true
		case "run.tool.fault", "run.tool.denied", "run.tool.circuit_open":
			step.Tool = traceStr(data, "tool")
			step.Decision = traceStr(data, "decision")
		case "run.agent.compacted", "run.agent.micro_compacted", "run.agent.trimmed", "run.agent.overflow_recovered":
			step.Tokens = traceInt(data, "saved_tokens")
			step.Degraded = traceBool(data, "degraded")
		case "run.agent.steered":
			step.Tokens = 0
		}
		// 模型调用的 token 记在 run.succeeded/run.agent.done 上。
		if e.Type == "run.succeeded" {
			tr.TotalTokens = runTokens(run)
		}
		// 步骤耗时 = 与下一步的时间差（事件是「点」，时间轴要的是「段」）。
		if i+1 < len(sorted) {
			step.DurationMS = sorted[i+1].OccurredAtMS - e.OccurredAtMS
			if step.DurationMS < 0 {
				step.DurationMS = 0
			}
		} else if run.FinishedAt != nil {
			if end, err := time.Parse(time.RFC3339, *run.FinishedAt); err == nil {
				step.DurationMS = end.UnixMilli() - e.OccurredAtMS
			}
		}
		// detail 只放一行摘要，且**必须**脱敏：它会原样出现在控制台与工单里。
		raw, _ := json.Marshal(data)
		step.Detail = traceDetail(e.Type, otelkit.RedactJSON(raw))
		tr.Steps = append(tr.Steps, step)
	}
	if tr.TotalTokens == 0 {
		tr.TotalTokens = runTokens(run)
	}
	// 总耗时：优先用 started/finished（真实墙钟），没有就退化为「首末事件差」。
	if run.StartedAt != nil {
		start, err1 := time.Parse(time.RFC3339, *run.StartedAt)
		end := now()
		if run.FinishedAt != nil {
			if v, err := time.Parse(time.RFC3339, *run.FinishedAt); err == nil {
				end = v
			}
		}
		if err1 == nil {
			tr.TotalDurationMS = end.Sub(start).Milliseconds()
			if tr.TotalDurationMS < 0 {
				tr.TotalDurationMS = 0
			}
		}
	}
	if tr.TotalDurationMS == 0 && len(sorted) > 1 {
		tr.TotalDurationMS = sorted[len(sorted)-1].OccurredAtMS - sorted[0].OccurredAtMS
	}
	return tr
}

// traceLabel 给人读的阶段名（事件类型本身是机器码，面板上直接显示很难懂）。
func traceLabel(typ string, data map[string]any) string {
	switch typ {
	case "run.started":
		return "开始"
	case "run.resumed":
		return "恢复执行"
	case "run.tool.call":
		return "调用工具 " + traceStr(data, "tool")
	case "run.tool.result":
		return "工具返回 " + traceStr(data, "tool")
	case "run.tool.denied":
		return "工具被拒 " + traceStr(data, "tool")
	case "run.tool.circuit_open":
		return "熔断短路 " + traceStr(data, "tool")
	case "run.tool.degraded":
		return "工具降级 " + traceStr(data, "tool")
	case "run.agent.compacted":
		return "上下文压缩"
	case "run.agent.micro_compacted":
		return "微压缩（旧工具结果占位）"
	case "run.agent.trimmed":
		return "窗口截断"
	case "run.agent.overflow_recovered":
		return "溢出自愈"
	case "run.agent.steered":
		return "运行中纠偏"
	case "run.agent.todo":
		return "计划更新"
	case "run.approval.required":
		return "等待人工确认"
	case "run.paused":
		return "挂起"
	case "run.agent.artifacts":
		return "产物回收"
	case "run.succeeded":
		return "完成"
	case "run.failed":
		return "失败"
	case "run.cancelled":
		return "取消"
	}
	return typ
}

// traceDetail 生成一行摘要：工具类事件只留 decision/字符数，其余留脱敏后的键值。
func traceDetail(typ string, redacted []byte) string {
	if typ == "run.node.delta" {
		return "" // 流式分片太多，摘要没有信息量
	}
	var m map[string]any
	if err := json.Unmarshal(redacted, &m); err != nil {
		return strings.TrimSpace(string(redacted))
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == "delta" {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
	}
	out := strings.Join(parts, " ")
	if len([]rune(out)) > 300 {
		out = string([]rune(out)[:300]) + "…"
	}
	return out
}

func traceStr(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

func traceBool(m map[string]any, k string) bool {
	if v, ok := m[k].(bool); ok {
		return v
	}
	return false
}

func traceInt(m map[string]any, k string) int64 {
	if v, ok := m[k].(float64); ok {
		return int64(v)
	}
	return 0
}

// runTokens 从 run.usage 取 token 总数（没有就是 0，不编造）。
func runTokens(run *domain.Run) int64 {
	var u struct {
		Tokens int64 `json:"tokens"`
	}
	_ = json.Unmarshal(run.Usage, &u)
	return u.Tokens
}
