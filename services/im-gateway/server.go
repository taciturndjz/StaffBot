// Package im 是 im-gateway 服务的装配点。
package imgateway

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/kit/bootstrap"
	jwtkit "staffbot/kit/jwt"
	"staffbot/kit/mq"
	kitredis "staffbot/kit/redis"
	"staffbot/kit/secret"
	"staffbot/services/im-gateway/adapter"
	"staffbot/services/im-gateway/adapters/cpclient"
	"staffbot/services/im-gateway/adapters/pg"
	"staffbot/services/im-gateway/adapters/rtclient"
	"staffbot/services/im-gateway/app"
	"staffbot/services/im-gateway/stream"
	imhttp "staffbot/services/im-gateway/transport/http"
)

const (
	Name = "im-gateway"
	Port = 8081
)

// Routes 返回统一入站 webhook 与控制台渠道管理 Gin 引擎。
func Routes(h *imhttp.Handler) *gin.Engine {
	r := bootstrap.NewEngine(Name)
	h.Register(r)
	return r
}

func Start(cfg *Config) (*gin.Engine, error) {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("svc", Name)
	pool, err := pgxpool.New(context.Background(), cfg.Postgres.DSN)
	if err != nil {
		return nil, fmt.Errorf("pg pool: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		return nil, fmt.Errorf("pg ping: %w", err)
	}
	box, err := secret.New(cfg.Crypto.Key)
	if err != nil {
		return nil, err
	}
	cp, err := cpclient.Dial(cfg.Peers.ControlPlane)
	if err != nil {
		return nil, err
	}
	rt, err := rtclient.Dial(cfg.Peers.Runtime)
	if err != nil {
		return nil, err
	}
	reg := adapter.NewRegistry(adapter.Feishu{}, adapter.DingTalk{}, adapter.Webhook{})
	svc := app.New(pg.New(pool), box, cp, rt, reg, cfg.Tenant, cfg.Peers.BaseURL, log)
	lim, _ := kitredis.NewLimiter(cfg.Redis.Addr, kitredis.TokenBucketConfig{Rate: 2, Burst: 2}, log)
	svc.Coalescer = stream.NewCoalescer(stream.Options{Limiter: lim, Log: log})
	// 出站投递走 Redis Streams 消费（含流式 run.node.delta 与终态/审批）；未配置 Redis 时不启动消费者。
	cons, err := mq.NewConsumer(mq.Config{Addr: cfg.Redis.Addr, Group: cfg.MQ.Group, Retry: cfg.MQ.Retry},
		[]mq.Subscription{{Topic: cfg.MQ.Topic}}, func(ctx context.Context, m mq.Message) error {
			return svc.HandleRunEvent(ctx, m.Payload)
		})
	if err != nil {
		return nil, err
	}
	if cons != nil {
		if err := cons.Start(); err != nil {
			return nil, err
		}
		log.Info("mq consumer started", "group", cfg.MQ.Group, "topic", cfg.MQ.Topic)
	} else {
		// 没有 Redis = 没有任何 IM 出站投递（卡片、终态、审批卡全部不会到达）。
		// 这是严重降级，必须 ERROR 而不是静默：入站看起来一切正常，用户却收不到回复。
		log.Error("mq disabled: no Redis addr, IM outbound delivery will NOT happen",
			"hint", "set SB_REDIS_ADDR (compose: redis:6379)")
	}

	h := &imhttp.Handler{Svc: svc, JWT: jwtkit.New([]byte(cfg.Auth.JWTSecret), time.Duration(cfg.Auth.TokenTTL)*time.Second),
		Authz: cp, InternalSecret: cfg.InternalSecret}

	return Routes(h), nil
}
