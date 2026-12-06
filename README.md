# StaffBot

企业级 **IM 原生数字员工平台**。第一入口是飞书群/私聊，不是网页。

- Go 1.26（Gin + 原生 gRPC，**5 个服务**）+ TS（控制台，Vite + React 19 + 自研 Magpie CSS 设计系统「紫鸢」）
- 中间件只有 **Postgres 16（pgvector）+ Redis 7**：事件总线是 Redis Streams，寻址是 compose DNS + 静态 `DialGRPC`
- 单一 AgentSpec(agent/v2) + 原生 tool_calls Harness 跑所有数字员工；IM 原生会话、文档级 ACL（下推 SQL）、三级静态权限 + 单步审批
- 设计基线在 `docs/`（本地私有，不入库）；执行规约在 `AGENTS.md`（本地私有）；当前进度、验收清单与代码实况在 `.ai/`（本地私有，不入库）。公开仓库只含代码、契约与构建配置。

## 前置条件

| 依赖 | 本机实测版本 | 用于 |
| :--- | :--- | :--- |
| Git Bash | 任意版本（PATH 内可用） | 所有命令按 Bash 语法执行（`Makefile` 已 `SHELL := bash`） |
| Go | 1.26.5（`go.mod` 要求 1.26） | 5 个服务、`make check` |
| GNU make | 4.4.1 | 全部构建/门禁命令 |
| Docker Desktop + compose v2 | 需先手动启动 daemon | `make infra` / `up` / `release` / `deploy` |
| Node.js + npm | 24.18 / 11.16（Vite 8 要求 ≥20.19） | `npm --prefix web ...` |
| buf / goose / protoc-gen-go*（sqlc 已装未启用） | 与 `contracts/proto/buf.gen.yaml` 版本一致 | `make gen` / `make migrate` |
| openapi-typescript | `web/` 开发依赖 | `make gen` / `make api-check` |

`make check` 只需要 Git Bash + Go + Node；Docker 相关目标在 daemon 未启动时会失败（属预期）。

> **凭据**：仓库内不含任何真实凭据。`services/*/config.yaml` 里的 `dev://` 前缀值是本地开发容器的默认口令（明显假值），生产必须改成 `secret://<ENV_NAME>` 由环境变量注入。提交前跑 `make secrets-scan`（已并入 `make check`）。

## 快速开始

```bash
make infra          # pg(15432) + redis（开发快循环；宿主机 6379 被占时 SB_REDIS_PORT=16379 make infra）
make dev SVC=runtime # 本地跑单个服务（SB_PORT 覆盖端口）
curl localhost:8083/healthz

make up             # 全栈：compose --profile core（5 个服务各自独立镜像 staffbot/<svc>:${SB_TAG}）
make seed           # 幂等：默认租户 + 3 个内置角色 + 3 个演示账号 + 3 个团队
make migrate SVC=cp # 迁移（cp / rt / im / cap / trg 各自独立版本表，各一份 0001_init.sql）
make check          # 提交前门禁：gofmt + go vet + go test + tsc + vitest + route + secrets-scan
make e2e            # 全栈 + Fake Multi-IM Provider 端到端回归

# 单服务独立发布/回滚（不动其它服务）
make release SVC=runtime SB_TAG=v0.1.0   # docker compose build runtime → staffbot/runtime:v0.1.0
make deploy  SVC=runtime SB_TAG=v0.1.0   # docker compose up -d --no-deps runtime

npm --prefix web install && make web   # 控制台 http://localhost:5273（/api → 8082）
```

| 服务 | 端口 | 宿主机发布 |
| :--- | :--- | :--- |
| im-gateway | 8081 | 对外（唯一入口，飞书回调） |
| control-plane | 8082 | 仅 127.0.0.1 |
| runtime | 8083 | 仅 127.0.0.1 |
| capability-hub | 8084 | 仅 127.0.0.1 |
| trigger-svc | 8085 | 仅 127.0.0.1 |
| postgres / redis | 15432→5432 / 6379 | 仅开发（minio 在 `objects` profile） |

## 目录

```
contracts/          跨服务唯一契约（禁止放实现）
  proto/            buf 工作区：common/control/runtime/capability/knowledge
  gen/go/           buf 生成物（禁止手改）
  dsl/              AgentSpec(agent/v2) + Harness 主循环 + 上下文压缩 + cron 纯函数
  errors/           统一错误形态 SB-<DOMAIN>-<4位>
kit/                纯基础设施（禁止 import services/ 或 contracts/）
  bootstrap/        Gin 引擎（RequestID/slog/Recovery）+ 健康探针 + 优雅退出
  config/           服务级 YAML（KnownFields 严格）+ env 覆盖 + dev:// secret://
  idgen/ secret/    UUIDv7 / AES-GCM 信封加密
  jwt/ discovery/   HS256（cp 签发、im 校验）/ DialGRPC（静态地址 + otelkit 拦截器）
  mq/               Redis Streams 生产/消费（顺序消费 + XAUTOCLAIM 重投 + DLQ）+ 内存实现
  redis/            Lua 2QPS 令牌桶 / 会话串行租约 / 纠偏队列 / 取消广播
  objstore/         local 与 S3 兼容对象存储（头像、附件、产物）
  otelkit/          traceparent 解析与 span 注入 + 脱敏
  archtest/         服务边界守卫（AST 强制，含负向用例）
services/<svc>/     5 个完全自包含的服务（im-gateway / control-plane / runtime /
                    capability-hub / trigger-svc）
  cmd/main.go       唯一装配根
  domain|app|ports|adapters|transport/   业务分层
  migrations/       goose（随服务目录走，独立版本表，各一份 0001_init.sql）
  config.yaml       仅含本服务字段
  Dockerfile        只拷 contracts + kit + 本服务
api/                OpenAPI 源：openapi.json（85 条控制台路径）
web/                控制台（Vite + React 19 + 自研 Magpie CSS 设计系统「紫鸢」）
deploy/
  compose.yaml      入口（include infra + services）
  infra/            PG(pgvector) + Redis
  services/*.yaml   每服务独立 fragment（独立镜像 staffbot/<svc>:${SB_TAG}）
e2e/                Fake Multi-IM Provider（:18099）+ 全栈回归（A/B/C/D/E/F/G/H/I/K/M/N/U）
```

单个服务可独立开发与发布：`make dev SVC=runtime`、`go test ./services/runtime/...`、
`make release SVC=runtime SB_TAG=v1.2.3`。
整仓仍是单根 `go.mod`（Monorepo）；服务间只走 gRPC / Redis Streams，边界由 `kit/archtest` 强制。

`make gen / migrate / e2e / api-check / bench` 均已实装并纳入门禁（`make bench` 只统计 IM 提交与吞吐 + 容器占用）。

## 许可证

[MIT](LICENSE) —— 可自由使用、修改、分发、商用，仅需保留版权与许可声明。
