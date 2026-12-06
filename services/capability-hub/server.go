// Package caphub 是 capability-hub 服务的装配点：Name、Port、路由、gRPC 与后台回收都归它。
package caphub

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

	capabilityv1 "staffbot/contracts/gen/go/staffbot/capability/v1"
	"staffbot/kit/bootstrap"
	configpkg "staffbot/kit/config"
	"staffbot/kit/objstore"
	"staffbot/services/capability-hub/adapters/docker"
	"staffbot/services/capability-hub/adapters/mcp"
	"staffbot/services/capability-hub/adapters/pg"
	"staffbot/services/capability-hub/app"
	"staffbot/services/capability-hub/ports"
	capgrpc "staffbot/services/capability-hub/transport/grpc"
)

const (
	Name = "capability-hub"
	Port = 8084
)

// Routes 返回本服务独享的 Gin 引擎；/healthz 由 bootstrap 统一注册。
// 能力面全部走 gRPC（runtime 是唯一调用方），不再有 HTTP 业务面。
func Routes() *gin.Engine {
	return bootstrap.NewEngine(Name)
}

// Start 建立依赖并启动 gRPC 服务（HTTP 由 bootstrap.Serve 启动）。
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
	store := pg.New(pool)
	box := docker.New(docker.Options{
		Host: cfg.Sandbox.DockerHost, Image: cfg.Sandbox.Image, ContainerPrefix: "sb-cap",
	}, store)
	svc := app.New(box, store, log)
	// MCP：SSRF 守卫按 SB_MCP_ALLOWLIST 建（默认空 = 严禁私网/回环/云元数据）。
	// 装配根（这里）是唯一允许 import adapters 的地方。
	guard := mcp.NewGuardFromEnv()
	svc.Outbound = guard
	svc.MCP = mcp.New(guard)
	svc.CryptoKey = cfg.Crypto.Key
	// 对象存储（附件/产物/基线 manifest）：直接读本服务配置/env，不再向 control-plane 拉取。
	objOpts := cfg.Objects.Objstore()
	if strings.EqualFold(objOpts.Backend, "s3") && configpkg.InternalSecretLooksDefault(cfg.InternalSecret) {
		log.Warn("SB_INTERNAL_SECRET 仍是 dev 默认值或为空，但已在用 S3：上线前必须覆盖",
			"hint", "SB_INTERNAL_SECRET=<32+ 随机字符>")
	}
	if objOpts.Enabled() {
		objs, err := objstore.OpenStore(objOpts)
		if err != nil {
			return nil, err
		}
		svc.Objects = objs
		// local 后端是 control-plane 与本服务共享的命名卷：两边以不同 uid 运行
		// （本服务 root 才能开 docker.sock，cp 是非 root），卷首次挂载沿用镜像属主 root，
		// 于是 cp 写附件会 EACCES（对外表现是「附件保存失败」503）。
		// 谁以 root 起谁负责放开目录权限；多副本/生产用 s3，不依赖这一条。
		if strings.EqualFold(objOpts.Backend, "local") && objOpts.Dir != "" {
			if cerr := os.Chmod(objOpts.Dir, 0o777); cerr != nil { // ponytail: 单机共享卷，仅 local 后端
				log.Warn("object dir not writable by peers", "dir", objOpts.Dir, "err", cerr)
			}
		}
	}
	if !cfg.Sandbox.Enabled {
		// 明确关掉：ListTools 返回空（runtime 因此不暴露 fs.*/shell.exec），Call 直接 business。
		svc.Enabled = false
		log.Warn("sandbox disabled by config: fs.*/shell.exec will not be offered")
	}

	srv := &capgrpc.Server{Svc: svc}
	lis, err := net.Listen("tcp", ":"+strconv.Itoa(cfg.GRPCPort))
	if err != nil {
		return nil, fmt.Errorf("grpc listen: %w", err)
	}
	gs := bootstrap.NewGRPCServer()
	capabilityv1.RegisterToolServiceServer(gs, srv)
	capabilityv1.RegisterSkillServiceServer(gs, srv)
	capabilityv1.RegisterMCPServiceServer(gs, srv)
	capabilityv1.RegisterWorkspaceServiceServer(gs, srv)
	go func() {
		log.Info("grpc listening", "addr", lis.Addr().String())
		if err := gs.Serve(lis); err != nil {
			log.Error("grpc serve", "err", err)
		}
	}()

	if cfg.Sandbox.Enabled {
		idle := parseDur(cfg.Sandbox.IdleTimeout, 15*time.Minute)
		retention := parseDur(cfg.Sandbox.Retention, 24*time.Hour)
		go reapLoop(context.Background(), box, store, log, idle, retention)
	}
	return Routes(), nil
}

// reapLoop 每 60s 一轮，两段回收：
//   ready 且闲置 > idle      → 停容器（命名卷保活，下次 Ensure 直接 start）
//   stopped 且闲置 > retention → 删容器 + 删卷（真正释放磁盘）
//
// 两段都不能省：只做第一段会让卷无限堆积，只做第二段则要求容器先被停过。
// ponytail: 单副本定时器；多副本靠「停已停的容器是幂等的」与唯一键收敛。

// refOf 把持久化行还原成 Sandbox 需要的引用。
func refOf(tenantID, workspaceID string) ports.WorkspaceRef {
	return ports.WorkspaceRef{TenantID: tenantID, WorkspaceID: workspaceID}
}

// parseDur 解析 "15m"/"24h"；非法值回落默认（配置写错不该让服务起不来）。
func parseDur(v string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	return def
}

func reapLoop(ctx context.Context, box *docker.Client, store *pg.Store, log *slog.Logger,
	idle, retention time.Duration) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		// 第一段：闲置暂停（命名卷保活，下次 Ensure 直接 start）。
		ready, err := store.SessionsByStatus(ctx, "ready", time.Now().Add(-idle), 50)
		if err != nil {
			log.Warn("reaper scan ready", "err", err)
		}
		for _, r := range ready {
			ref := refOf(r.TenantID, r.WorkspaceID)
			if err := box.Stop(ctx, ref); err != nil {
				log.Warn("reaper stop", "workspace", r.WorkspaceID, "err", err)
				continue
			}
			r.Status, r.LastError = "stopped", "reaped(idle)"
			// MarkStopped 不动 last_active_at：回收动作不是「活动」，
			// 刷掉时间会让 retention 计时重新开始（卷就永远删不掉）。
			_ = store.MarkStopped(ctx, &r)
			log.Info("sandbox stopped", "workspace", r.WorkspaceID,
				"idle", time.Since(r.LastActiveAt).Round(time.Minute))
		}
		// 第二段：超保留期连容器带卷删除。
		stopped, err := store.SessionsByStatus(ctx, "stopped", time.Now().Add(-retention), 50)
		if err != nil {
			log.Warn("reaper scan stopped", "err", err)
		}
		for _, r := range stopped {
			ref := refOf(r.TenantID, r.WorkspaceID)
			if err := box.Remove(ctx, ref); err != nil {
				log.Warn("reaper remove", "workspace", r.WorkspaceID, "err", err)
				continue
			}
			r.LastError = "reaped(retention)"
			_ = store.MarkStopped(ctx, &r)
			log.Info("sandbox removed", "workspace", r.WorkspaceID,
				"idle", time.Since(r.LastActiveAt).Round(time.Minute))
		}
	}
}
