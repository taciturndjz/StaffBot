// Package rt 是 runtime 服务的装配点：Name、Port、路由与 gRPC 服务都归它。
package runtimesvc

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	runtimev1 "staffbot/contracts/gen/go/staffbot/runtime/v1"
	"staffbot/kit/bootstrap"
	"staffbot/kit/mq"
	kitredis "staffbot/kit/redis"
	"staffbot/services/runtime/adapters/capclient"
	"staffbot/services/runtime/adapters/cpclient"
	"staffbot/services/runtime/adapters/pg"
	"staffbot/services/runtime/app"
	rtgrpc "staffbot/services/runtime/transport/grpc"
)

const (
	Name = "runtime"
	Port = 8083
)

// 服务边界：internal/rt 下的 app/domain/ports 分层由 arch_test 与 import 规则守护。

// Routes 返回本服务独享的 Gin 引擎；/healthz 由 bootstrap 统一注册。
// runtime 不对外提供 HTTP 业务面：控制台经 control-plane 代理，IM 经 gRPC。
func Routes() *gin.Engine { return bootstrap.NewEngine(Name) }

// Start 建立依赖并启动 gRPC 服务（HTTP 由 bootstrap.Serve 启动）。
func Start(cfg *Config) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("svc", Name)
	pool, err := pgxpool.New(context.Background(), cfg.Postgres.DSN)
	if err != nil {
		return fmt.Errorf("pg pool: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("pg ping: %w", err)
	}
	cp, err := cpclient.Dial(cfg.Peers.ControlPlane, cfg.Model.DefaultRoute)
	if err != nil {
		return err
	}
	store := pg.New(pool, cfg.MQ.Topic)
	svc := app.New(store, cp, cp, cp, log)
	// 沙箱未配置时不注入 Cap：agentToolSchemas 就不会暴露 fs.*/shell.exec（明确不可用，不假装）。
	if cfg.Peers.CapabilityHub != "" {
		capCli, err := capclient.Dial(cfg.Peers.CapabilityHub)
		if err != nil {
			return err
		}
		svc.Cap = capCli
	}
	// 租约客户端跟随进程生命周期：Start 返回后进程仍在跑，这里不能 defer 关闭（否则续期/加锁立刻失效）。
	locker, _ := kitredis.NewLocker(cfg.Redis.Addr, log)
	svc.ConvLock = locker
	// 纠偏队列与取消广播也必须走 Redis：否则「多副本」下
	// 纠偏发给 B 副本而 run 跑在 A 副本 → 消息躺到 TTL 过期；取消同理。
	queue, _ := kitredis.NewQueue(cfg.Redis.Addr, kitredis.QueueConfig{})
	svc.SteerQueue = queue
	bus, _ := kitredis.NewCancelBus(cfg.Redis.Addr, log)
	svc.CancelBus = bus

	// 事务性发件箱 → Redis Streams（未配置 Redis 时 Relay 只告警不投递）。
	pub, err := mq.NewRedis(mq.Config{Addr: cfg.Redis.Addr, Group: cfg.MQ.Group, Retry: cfg.MQ.Retry})
	if err != nil {
		return err
	}
	svc.Relay = app.NewRelay(store, pub, log)
	rootCtx := context.Background()
	go svc.Relay.Run(rootCtx)
	go svc.StartReclaimer(rootCtx, 10*time.Second)
	svc.StartApprovalSweeper(rootCtx, 30*time.Second)
	// 取消订阅随进程退出（不 defer：Start 返回后进程还在跑；rootCtx 生命周期与本进程一致）。
	svc.RunCancelSubscriber(rootCtx)

	srv := &rtgrpc.Server{Svc: svc, InternalSecret: cfg.InternalSecret}

	lis, err := net.Listen("tcp", ":"+strconv.Itoa(cfg.GRPCPort))
	if err != nil {
		return fmt.Errorf("grpc listen: %w", err)
	}
	gs := bootstrap.NewGRPCServer()
	runtimev1.RegisterRunServiceServer(gs, srv)
	go func() {
		log.Info("grpc listening", "addr", lis.Addr().String())
		if err := gs.Serve(lis); err != nil {
			log.Error("grpc serve", "err", err)
		}
	}()
	return nil
}
