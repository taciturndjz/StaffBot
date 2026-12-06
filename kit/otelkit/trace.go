// Package otelkit 是纯基础设施层的 W3C 追踪与脱敏工具（零业务依赖，禁 import services/contracts/dsl）。
//
// 为什么不用 OpenTelemetry SDK：我们只需要三件事——traceparent 的**格式**、跨 HTTP/gRPC 的
// **传播**、出口**脱敏**。SDK 带来的是 exporter/采样器/全局状态机，而它的 Span 是进程内对象，
// 与「一个 run 跨暂停、跨恢复、跨副本」的生命周期并不吻合。trace_id 对我们是**数据**
// （存进 rt.run、事件、checkpoint），只做格式与传播就够了。
package otelkit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// TraceParent 是 W3C traceparent 的四个字段（version-traceid-spanid-flags）。
type TraceParent struct {
	Version string // 固定 "00"
	TraceID string // 32 hex
	SpanID  string // 16 hex
	Flags   string // "01" = sampled
}

const (
	traceIDLen = 32
	spanIDLen  = 16
	// Sampled 是默认 flags：我们不做采样决策（事件本来就全存），保留 01 便于下游识别。
	Sampled = "01"
)

// ErrInvalidTraceParent 表示格式不合法（调用方应视作「没有传入」而不是 500）。
var ErrInvalidTraceParent = errors.New("invalid traceparent")

// NewTraceID 生成 32 位小写 hex（全零被 W3C 明确禁止）。
func NewTraceID() string {
	for {
		b := make([]byte, traceIDLen/2)
		if _, err := rand.Read(b); err != nil {
			// crypto/rand 失败是系统级故障：用时间退化会让 trace 碰撞，宁可 panic。
			panic("otelkit: 无法生成随机数: " + err.Error())
		}
		hexed := hex.EncodeToString(b)
		if hexed != strings.Repeat("0", traceIDLen) {
			return hexed
		}
	}
}

// NewSpanID 生成 16 位小写 hex。
func NewSpanID() string {
	b := make([]byte, spanIDLen/2)
	if _, err := rand.Read(b); err != nil {
		panic("otelkit: 无法生成随机数: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// FormatTraceParent 组装 traceparent 头。
func FormatTraceParent(traceID, spanID string) string {
	return fmt.Sprintf("00-%s-%s-%s", traceID, spanID, Sampled)
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// ParseTraceParent 解析 traceparent（大小写不敏感，容忍前后空白）。
//
// 校验按 W3C 规范：版本 2 hex、trace-id 32 hex 且非全零、span-id 16 hex 且非全零、flags 2 hex。
// 不合法的输入一律返回 ErrInvalidTraceParent —— 调用方应「新建」而不是报错给用户
// （一个坏掉的客户端头不该让请求失败，但**也绝不能**被当成有效父上下文）。
func ParseTraceParent(raw string) (TraceParent, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return TraceParent{}, ErrInvalidTraceParent
	}
	parts := strings.Split(raw, "-")
	if len(parts) != 4 {
		return TraceParent{}, ErrInvalidTraceParent
	}
	if !isHex(parts[0], 2) {
		return TraceParent{}, ErrInvalidTraceParent
	}
	traceID, spanID, flags := strings.ToLower(parts[1]), strings.ToLower(parts[2]), strings.ToLower(parts[3])
	if !isHex(traceID, traceIDLen) || traceID == strings.Repeat("0", traceIDLen) {
		return TraceParent{}, ErrInvalidTraceParent
	}
	if !isHex(spanID, spanIDLen) || spanID == strings.Repeat("0", spanIDLen) {
		return TraceParent{}, ErrInvalidTraceParent
	}
	if !isHex(flags, 2) {
		return TraceParent{}, ErrInvalidTraceParent
	}
	return TraceParent{Version: strings.ToLower(parts[0]), TraceID: traceID, SpanID: spanID, Flags: flags}, nil
}

// SpanContext 是当前 span 的最小信息（trace_id + span_id + 与父的链接）。
type SpanContext struct {
	TraceID string
	SpanID  string
	// Linked 是「暂停时刻的 traceparent」（恢复段才有值）：跨暂停的两段执行靠它关联。
	Linked string
}

// WithSpan 把 SpanContext 放进 ctx。
func WithSpan(ctx context.Context, sc SpanContext) context.Context {
	return context.WithValue(ctx, spanKey{}, sc)
}

type spanKey struct{}

// SpanFrom 取当前 span；没有则返回 false。
func SpanFrom(ctx context.Context) (SpanContext, bool) {
	sc, ok := ctx.Value(spanKey{}).(SpanContext)
	if !ok || sc.TraceID == "" {
		return SpanContext{}, false
	}
	return sc, true
}

// TraceID 取当前 ctx 的 trace_id（没有返回空串）。
func TraceID(ctx context.Context) string {
	if sc, ok := SpanFrom(ctx); ok {
		return sc.TraceID
	}
	return ""
}

// NewChildSpan 基于当前 ctx 派生一个子 span（trace_id 不变，span_id 新生成）。
// 没有父 span 时新建一条 trace（这是入口处的行为）。
func NewChildSpan(ctx context.Context) (context.Context, SpanContext) {
	if parent, ok := SpanFrom(ctx); ok {
		sc := SpanContext{TraceID: parent.TraceID, SpanID: NewSpanID(), Linked: parent.Linked}
		return WithSpan(ctx, sc), sc
	}
	sc := SpanContext{TraceID: NewTraceID(), SpanID: NewSpanID()}
	return WithSpan(ctx, sc), sc
}

// StartSpan 是入口用的便捷函数：优先用入站 traceparent，其次用已有 ctx 的 span，最后新建。
func StartSpan(ctx context.Context, traceparent string) (context.Context, SpanContext) {
	if tp, err := ParseTraceParent(traceparent); err == nil {
		sc := SpanContext{TraceID: tp.TraceID, SpanID: NewSpanID()}
		return WithSpan(ctx, sc), sc
	}
	return NewChildSpan(ctx)
}

// TraceParent 用当前 span 组装 traceparent 头（没有 span 返回空串）。
func (s SpanContext) TraceParent() string {
	if s.TraceID == "" || s.SpanID == "" {
		return ""
	}
	return FormatTraceParent(s.TraceID, s.SpanID)
}
