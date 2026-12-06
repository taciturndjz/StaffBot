package otelkit

import (
	"context"
	"log/slog"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// 传输用的头/键名。
const (
	HeaderTraceParent = "traceparent"
	HeaderTraceID     = "X-Trace-Id"
	// MetadataKey 是 gRPC metadata 的键（gRPC 要求小写）。
	MetadataKey = "traceparent"
)

// SpanAccessor 让中间件不依赖具体 HTTP 框架：gin.Context 与 http.Request 都能实现。
type SpanAccessor interface {
	// IncomingTraceParent 读入站 traceparent（没有返回空串）。
	IncomingTraceParent() string
	// SetSpan 把解析后的 span 暴露给业务层（写 header / 存 context）。
	SetSpan(sc SpanContext)
}

// ResolveTrace 是中间件的核心逻辑：入站头优先，其次新建。
//
// 抽成纯函数是为了能离线单测（不拉 gin 也不起 HTTP server）。
func ResolveTrace(incoming string) SpanContext {
	if tp, err := ParseTraceParent(incoming); err == nil {
		return SpanContext{TraceID: tp.TraceID, SpanID: NewSpanID()}
	}
	return SpanContext{TraceID: NewTraceID(), SpanID: NewSpanID()}
}

// --- gRPC 拦截器：traceparent 走 metadata，跨语言（Python 只读头）也能接上 ---

// outgoingTraceParent 从 ctx 取 traceparent（供 client 拦截器写 metadata）。
func outgoingTraceParent(ctx context.Context) string {
	if sc, ok := SpanFrom(ctx); ok {
		return sc.TraceParent()
	}
	return ""
}

// UnaryServerInterceptor 在服务端从 metadata 解析 traceparent 并注入 ctx。
func UnaryServerInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		return handler(withIncomingMetadata(ctx), req)
	}
}

// StreamServerInterceptor 是流式版本。
func StreamServerInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		return handler(srv, &wrappedStream{ServerStream: ss, ctx: withIncomingMetadata(ss.Context())})
	}
}

func withIncomingMetadata(ctx context.Context) context.Context {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ctx
	}
	if vals := md.Get(MetadataKey); len(vals) > 0 {
		return WithSpan(ctx, ResolveTrace(vals[0]))
	}
	return ctx
}

// UnaryClientInterceptor 把当前 span 的 traceparent 写进 metadata。
func UnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return invoker(withOutgoingMetadata(ctx), method, req, reply, cc, opts...)
	}
}

// StreamClientInterceptor 是流式版本。
func StreamClientInterceptor() grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string,
		streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		return streamer(withOutgoingMetadata(ctx), desc, cc, method, opts...)
	}
}

func withOutgoingMetadata(ctx context.Context) context.Context {
	tp := outgoingTraceParent(ctx)
	if tp == "" {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, MetadataKey, tp)
}

// wrappedStream 让流式处理拿到的 ctx 带上 span。
type wrappedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w *wrappedStream) Context() context.Context { return w.ctx }

// LogTraceID 给 slog 加 trace_id（不改变调用方代码里的字段名）。
func LogTraceID(ctx context.Context, log *slog.Logger) *slog.Logger {
	if id := TraceID(ctx); id != "" {
		return log.With("trace_id", id)
	}
	return log
}
