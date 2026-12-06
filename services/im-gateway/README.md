# im-gateway

统一 IM 入站网关：验签/去重/归一化/出站投递/渠道管理（唯一对外端口）

| 项 | 值 |
| :--- | :--- |
| HTTP | `:8081`（`/healthz` + 业务面） |
| gRPC | `—` |
| 依赖 | control-plane（员工快照、鉴权）、runtime（SubmitTurn/Resume）、Postgres(im schema)、Redis(Streams sb-run-events 消费) |
| 配置 | `config.yaml`（本服务独占 schema，未知字段启动即失败） |
| 迁移 | `migrations/`（随服务目录走） |

## 独立性自检

```bash
go list -deps ./services/im-gateway/... | grep 'staffbot/services/' | grep -v '/im-gateway/'   # 必须为空
go build ./services/im-gateway/cmd                                                        # 只依赖 contracts + kit
make release SVC=im-gateway SB_TAG=local                                                  # 独立镜像
```

## 边界

- 只通过 `contracts/` 下的 gRPC/事件契约与其它服务通信，不 import 任何 `services/<other>`。
- 数据只读写自己的 schema（`im.*`）；跨服务数据由对方 API 提供。
