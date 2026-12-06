# trigger-svc

触发器（W4）：定时与事件触发，当前仅 /healthz

| 项 | 值 |
| :--- | :--- |
| HTTP | `:8085`（`/healthz` + 业务面） |
| gRPC | `—` |
| 依赖 | Postgres(trg schema)、runtime（SubmitTurn 提交） |
| 配置 | `config.yaml`（本服务独占 schema，未知字段启动即失败） |
| 迁移 | `migrations/`（随服务目录走，`0001_init.sql`） |

## 独立性自检

```bash
go list -deps ./services/trigger-svc/... | grep 'staffbot/services/' | grep -v '/trigger-svc/'   # 必须为空
go build ./services/trigger-svc/cmd                                                        # 只依赖 contracts + kit
make release SVC=trigger-svc SB_TAG=local                                                  # 独立镜像
```

## 边界

- 只通过 `contracts/` 下的 gRPC/事件契约与其它服务通信，不 import 任何 `services/<other>`。
- 数据只读写自己的 schema；跨服务数据由对方 API 提供。
