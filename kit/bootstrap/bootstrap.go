// Package bootstrap 是五个 Go 服务的唯一启动/退出路径。
// 每个 services/<svc>/cmd/main.go 只做装配：建 Gin 引擎 → 注册路由 → Serve，Serve 出错时非零退出。
package bootstrap

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"

	"staffbot/kit/idgen"
	"staffbot/kit/otelkit"
)

// NewGRPCServer 建带 trace 拦截器的 gRPC server。
//
// 统一在这里建：server 侧的 traceparent 解析一旦漏装，服务就会「自己新开一条 trace」，
// trace 面板上表现为链路在某个服务处断掉（比没有 trace 更容易误导排障）。
// 已显式传 grpc.ServerOption 的调用方不受影响（它们自己负责）。
func NewGRPCServer(opts ...grpc.ServerOption) *grpc.Server {
	base := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(otelkit.UnaryServerInterceptor()),
		grpc.ChainStreamInterceptor(otelkit.StreamServerInterceptor()),
	}
	return grpc.NewServer(append(base, opts...)...)
}

// IsHealthcheck 报告本进程是否只是容器健康探针（必须在装配依赖前调用，
// 否则 Start 会重复绑定已被主进程占用的端口）。
func IsHealthcheck() bool { return slices.Contains(os.Args[1:], "-healthcheck") }

// Probe 执行一次 /healthz 探测；端口同样受 SB_PORT 覆盖。
func Probe(port int) error {
	if raw := os.Getenv("SB_PORT"); raw != "" {
		if p, err := strconv.Atoi(raw); err == nil {
			port = p
		}
	}
	return probe(port)
}

// NewEngine 创建带统一中间件链（RequestID / slog 结构化访问日志 / JSON Recovery）的 Gin 引擎。
// /healthz 由 Serve 统一挂载，避免调用方重复注册。
func NewEngine(name string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("svc", name)
	r := gin.New()
	r.Use(traceMiddleware(), requestIDMiddleware(), accessLogMiddleware(log), recoveryMiddleware(log))
	return r
}

// traceMiddleware 解析入站 traceparent（无则新建）并回写响应头。
//
// 放在日志中间件**之前**：访问日志要靠它拿到 trace_id，否则日志与 span 对不上。
func traceMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		sc := otelkit.ResolveTrace(c.GetHeader(otelkit.HeaderTraceParent))
		if sc.TraceID == "" {
			sc = otelkit.ResolveTrace("")
		}
		c.Request = c.Request.WithContext(otelkit.WithSpan(c.Request.Context(), sc))
		c.Set("trace_id", sc.TraceID)
		c.Header(otelkit.HeaderTraceID, sc.TraceID)
		c.Header(otelkit.HeaderTraceParent, sc.TraceParent())
		c.Next()
	}
}

func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-Id")
		if id == "" {
			id = idgen.New()
			c.Request.Header.Set("X-Request-Id", id)
		}
		c.Header("X-Request-Id", id)
		c.Set("request_id", id)
		c.Next()
	}
}

func accessLogMiddleware(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		if c.Request.URL.Path == "/healthz" {
			return
		}
		// 禁止记录请求体、Authorization 或消息正文（AGENTS §5.13/§6）。
		log.Info("http",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"latency_ms", time.Since(start).Milliseconds(),
			"request_id", c.GetString("request_id"),
			// trace_id 与 span 属性同名：一处 grep 就能串起日志/事件/trace 视图。
			"trace_id", c.GetString("trace_id"),
		)
	}
}

func recoveryMiddleware(log *slog.Logger) gin.HandlerFunc {
	// io.Discard 阻止 Gin 默认把含 Authorization 头的原始请求 dump 到 stderr（AGENTS §5.13）。
	return gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, recovered any) {
		reqID := c.GetString("request_id")
		log.Error("http panic", "err", recovered, "path", c.Request.URL.Path, "request_id", reqID)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"code": "SB-INTERNAL-0001", "message": "内部错误", "request_id": reqID,
		})
	})
}

// Options 是 Serve 的装配参数。
type Options struct {
	Name     string
	HTTPPort int
	GRPCPort int
}

// Serve 绑定端口后阻塞运行，收到 SIGINT/SIGTERM 时在 15s 内退出。
// 端口优先级：SB_PORT > opts.HTTPPort。返回非 nil 时调用方必须以非零码退出
// （监听失败若当作成功退出，容器与编排会把它当干净退出，故障被吞掉）。
func Serve(opts Options, r *gin.Engine) error {
	name, port := opts.Name, opts.HTTPPort
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("svc", name)
	if raw := os.Getenv("SB_PORT"); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil || p <= 0 || p > 65535 {
			log.Error("SB_PORT 非法", "value", raw)
			os.Exit(1)
		}
		port = p
	}

	// distroless 镜像里没有 shell/curl，容器健康检查只能靠进程自己：
	// healthcheck: test: ["CMD", "/svc", "-healthcheck"]
	if slices.Contains(os.Args[1:], "-healthcheck") {
		if err := probe(port); err != nil {
			log.Error("healthcheck 失败", "err", err)
			return err
		}
		return nil
	}

	if r == nil {
		r = NewEngine(name)
	}
	r.GET("/healthz", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	addr := ":" + strconv.Itoa(port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Error("listen 失败", "addr", addr, "err", err)
		return err
	}
	srv := &http.Server{
		Handler:           r,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info("listening", "addr", ln.Addr().String())
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Error("serve 失败", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	if err != nil {
		log.Error("shutdown 失败", "err", err)
	}
	log.Info("stopped")
	return err
}

// probe 向本机 /healthz 发一次 GET，供 `-healthcheck` 子命令使用。
func probe(port int) error {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz 返回 %d", resp.StatusCode)
	}
	return nil
}
