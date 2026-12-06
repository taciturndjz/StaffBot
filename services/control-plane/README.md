# control-plane

控制面：登录/RBAC+ACL/员工创建流/A 类审批/模型网关/审计

| 项 | 值 |
| :--- | :--- |
| HTTP | `:8082`（`/healthz` + 业务面） |
| gRPC | `:9082` |
| 依赖 | runtime（运行代理）、Postgres(cp schema)、Redis（事件消费/催办冷却） |
| 配置 | `config.yaml`（本服务独占 schema，未知字段启动即失败） |
| 迁移 | `migrations/`（随服务目录走，`0001_init.sql`） |

## 独立性自检

```bash
go list -deps ./services/control-plane/... | grep 'staffbot/services/' | grep -v '/control-plane/'   # 必须为空
go build ./services/control-plane/cmd                                                        # 只依赖 contracts + kit
make release SVC=control-plane SB_TAG=local                                                  # 独立镜像
```

## 边界

- 只通过 `contracts/` 下的 gRPC/事件契约与其它服务通信，不 import 任何 `services/<other>`。
- 数据只读写自己的 schema（`cp.*`）；跨服务数据由对方 API 提供。
