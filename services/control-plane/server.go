// Package cp 是 control-plane 服务的装配点。
package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	controlv1 "staffbot/contracts/gen/go/staffbot/control/v1"
	knowledgev1 "staffbot/contracts/gen/go/staffbot/knowledge/v1"
	"staffbot/kit/bootstrap"
	configpkg "staffbot/kit/config"
	jwtkit "staffbot/kit/jwt"
	"staffbot/kit/objstore"
	kitredis "staffbot/kit/redis"
	"staffbot/kit/secret"
	"staffbot/services/control-plane/adapters/capclient"
	embedclient "staffbot/services/control-plane/adapters/embed"
	cffeishu "staffbot/services/control-plane/adapters/feishu"
	"staffbot/services/control-plane/adapters/pg"
	"staffbot/services/control-plane/adapters/rtclient"
	"staffbot/services/control-plane/app"
	cptransport "staffbot/services/control-plane/transport/grpc"
	cphttp "staffbot/services/control-plane/transport/http"
)

const (
	Name = "control-plane"
	Port = 8082
)

// Routes 返回控制台 API 的 Gin 引擎（挂载于 /api/console/v1）。
func Routes(h *cphttp.Handler) *gin.Engine {
	r := bootstrap.NewEngine(Name)
	h.Register(r.Group("/api/console/v1"))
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
	rt, err := rtclient.Dial(cfg.Peers.Runtime, cfg.InternalSecret)
	if err != nil {
		return nil, err
	}
	signer := jwtkit.New([]byte(cfg.Auth.JWTSecret), time.Duration(cfg.Auth.TokenTTL)*time.Second)
	svc := app.New(pg.New(pool), rt, signer, cfg.Tenant, log)
	svc.Env = cfg.Env
	// 催办冷却：配了 Redis 就跨副本共享（否则每个副本各刷一次，等于没冷却）。
	// **不能 defer 关闭**：Start 返回后进程还在跑，defer 会把客户端关掉，
	// 后续每次读冷却都报 "redis: client is closed"（然后 fail-open 静默失效）。
	if cool, _ := kitredis.NewCooldown(cfg.Redis.Addr); cool != nil {
		svc.Cool = cool
	}
	feishuClient := &cffeishu.Client{AppID: cfg.Feishu.AppID, AppSecret: cfg.Feishu.AppSecret, BaseURL: cfg.Feishu.BaseURL}
	if cfg.Embed.BaseURL != "" && cfg.Embed.Model != "" {
		svc.SetEmbedder(&embedclient.OpenAI{BaseURL: cfg.Embed.BaseURL, APIKey: cfg.Embed.APIKey,
			Model: cfg.Embed.Model, DimN: cfg.Embed.Dim})
	}
	svc.SetDocFetcher(feishuClient)
	svc.SetNotifier(&app.HTTPNotifier{BaseURL: cfg.Peers.IMGateway, Secret: cfg.InternalSecret})
	if cfg.Peers.Trigger != "" {
		svc.SetTrigger(&app.HTTPTrigger{BaseURL: cfg.Peers.Trigger, Secret: cfg.InternalSecret})
	}
	box, berr := secret.New(cfg.Auth.JWTSecret)
	if berr != nil {
		log.Warn("secret box unavailable: 存储配置/渠道凭据的加密落库不可用", "err", berr)
	} else {
		svc.Secret = box
	}
	// 对象存储直接读本服务配置/env（SB_OBJSTORE_*），不再有控制台动态切换与迁移台。
	objsOpts := cfg.Objects.Objstore()
	if strings.EqualFold(objsOpts.Backend, "s3") && configpkg.InternalSecretLooksDefault(cfg.InternalSecret) {
		log.Warn("SB_INTERNAL_SECRET 仍是 dev 默认值或为空，但已在用 S3 对象存储：上线前必须覆盖",
			"hint", "SB_INTERNAL_SECRET=<32+ 随机字符>")
	}
	if objs, err := objstore.OpenStore(objsOpts); err == nil {
		svc.Objects = objs
	} else {
		// 对象存储没配好不阻断启动（附件/产物/图标接口会明确 503），但必须留 WARN。
		log.Warn("object store unavailable: 附件/产物/图标接口将返回 503", "err", err)
	}
	h := &cphttp.Handler{Svc: svc, InternalSecret: cfg.InternalSecret}

	lis, err := net.Listen("tcp", ":"+strconv.Itoa(cfg.GRPCPort))
	if err != nil {
		return nil, fmt.Errorf("grpc listen: %w", err)
	}
	gs := bootstrap.NewGRPCServer()
	// 明确宣告模型通路：dry_run 时回答是本地回声桩（不是模型语义回答），绝不静默。
	if cfg.Model.DryRun {
		log.Warn("model gateway in DRY_RUN: 回答为本地回声桩，接真实 provider 请设 SB_MODEL_DRY_RUN=false + SB_MODEL_BASE_URL/API_KEY")
	} else if cfg.Model.APIKey == "" && !strings.HasPrefix(cfg.Model.BaseURL, "http://host.docker.internal") {
		log.Warn("model gateway 未配置 SB_MODEL_API_KEY，调用真实 provider 可能失败")
	}
	modelClient := app.NewModelClient(cfg.Model.BaseURL, cfg.Model.APIKey, cfg.Model.ModelName)
	svc.SetModel(modelClient, cfg.Model.DryRun)
	// 能力目录的「沙箱文件」按部署事实翻绿：接了 capability-hub 才 available=true。
	svc.SandboxReady = cfg.Peers.CapabilityHub != ""
	if cfg.Peers.CapabilityHub != "" {
		// 技能 CRUD 走 gRPC 代理（cap.skill 归 capability-hub 独占，cp 不直连表）。
		capCli, err := capclient.Dial(cfg.Peers.CapabilityHub)
		if err != nil {
			return nil, err
		}
		svc.Skills = &capclient.Adapter{C: capCli}
		svc.MCP = &capclient.Adapter{C: capCli}
		svc.WorkspaceFiles = &capclient.Adapter{C: capCli}
	}
	srv := &cptransport.Server{Svc: svc, DryRun: cfg.Model.DryRun, Model: modelClient}
	controlv1.RegisterEmployeeServiceServer(gs, srv)
	controlv1.RegisterAuthzServiceServer(gs, srv)
	controlv1.RegisterModelGatewayServer(gs, srv)
	knowledgev1.RegisterKnowledgeServiceServer(gs, &cptransport.KnowledgeServer{Svc: svc})
	go func() {
		log.Info("grpc listening", "addr", lis.Addr().String())
		if err := gs.Serve(lis); err != nil {
			log.Error("grpc serve", "err", err)
		}
	}()
	return Routes(h), nil
}
