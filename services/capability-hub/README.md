# capability-hub

能力中心（W4）：工具注册与 MCP 代理，当前仅 /healthz

| 项 | 值 |
| :--- | :--- |
| HTTP | `:8084`（`/healthz` + 业务面） |
| gRPC | `:9084` |
| 依赖 | capability-hub（工具/Workspace gRPC 调用方=control-plane、runtime）、Postgres(cap schema)、Docker Engine |
| 配置 | `config.yaml`（本服务独占 schema，未知字段启动即失败） |
| 迁移 | `migrations/`（随服务目录走，`0001_init.sql`） |

## 独立性自检

```bash
go list -deps ./services/capability-hub/... | grep 'staffbot/services/' | grep -v '/capability-hub/'   # 必须为空
go build ./services/capability-hub/cmd                                                        # 只依赖 contracts + kit
make release SVC=capability-hub SB_TAG=local                                                  # 独立镜像
```

## 边界

- 只通过 `contracts/` 下的 gRPC/事件契约与其它服务通信，不 import 任何 `services/<other>`。
- 数据只读写自己的 schema；跨服务数据由对方 API 提供。
