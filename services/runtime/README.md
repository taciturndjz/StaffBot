# runtime

运行引擎：幂等受理、DSL 图执行、checkpoint 挂起/恢复、事件发布

| 项 | 值 |
| :--- | :--- |
| HTTP | `:8083`（`/healthz` + 业务面） |
| gRPC | `:9083` |
| 依赖 | control-plane（版本快照/模型网关）、capability-hub（工具）、Postgres(rt schema)、Redis(Streams sb-run-events 生产) |
| 配置 | `config.yaml`（本服务独占 schema，未知字段启动即失败） |
| 迁移 | `migrations/`（随服务目录走，`0001_init.sql`） |

## 独立性自检

```bash
go list -deps ./services/runtime/... | grep 'staffbot/services/' | grep -v '/runtime/'   # 必须为空
go build ./services/runtime/cmd                                                        # 只依赖 contracts + kit
make release SVC=runtime SB_TAG=local                                                  # 独立镜像
```

## 边界

- 只通过 `contracts/` 下的 gRPC/事件契约与其它服务通信，不 import 任何 `services/<other>`。
- 数据只读写自己的 schema（`rt.*`）；跨服务数据由对方 API 提供。
