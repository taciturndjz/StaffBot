# e2e — Phase 1 全栈端到端回归

`make e2e` = 起 compose 全栈（`--profile core --wait`）+ `go run ./e2e`。

## 组成

```
e2e/
  main.go     # Fake Multi-IM Provider（:18099）+ 四个场景
```

Fake Provider 复用与 `internal/im` **相同的签名算法**造入站请求，并同时充当三端出站接收端
（飞书 / 钉钉 / 通用 Webhook 共用 `/reply/<key>`，按 provider 报文形状归一化）。

## 四个场景（对应 CP-6）

| 场景 | 内容 | 关键断言 |
| :--- | :--- | :--- |
| A | 创建 2 个员工、绑定 3+3 渠道、提审、管理员批准 | creator 审批 403；员工 published；`cp.audit_log` 有 `approval.decide` |
| B | 三端各发一条签名消息 + 同一事件重放 10 次 | 30s 内各端收到回复；重放不增加回复 |
| C | 两个含 `human_approval` 的 run：控制台恢复 + IM 卡片回调恢复 | 暂停→恢复→终态；钉钉 Thread 降级文案可见 |
| D | member 跨可见性、`/admin/*`、降级后旧 Token | 404 / 403 / 401（`perm_epoch` 秒级） |

## 前置与清理

- Docker daemon + 镜像；`deploy/seed/seed.sql` 已执行（`make seed`）。
- 每次运行会创建 `e2e-*` 员工与 `a-*/c-*` 渠道；需要干净数据时按前缀清理即可。
- 本机端口：`18099`（Fake Provider）、`8081–8086`（服务）。

## 浏览器版式冒烟（`make ui-smoke`）

`e2e/ui_dropdown_layout.mjs`：用本机 Chrome + Node 自带 WebSocket 直连 CDP，**零 npm 依赖、不下载 Playwright 浏览器**。
断言注册页「所属分组」下拉：选项数 = `/teams` 团队数、标签互不重复、相邻项不重叠、行高容纳两行内容、内容不溢出到下一行。

存在的理由：jsdom 没有排版引擎，「两行内容塞进 30px 定高 → 选项互相重叠、看起来像几个同名项」只有真实几何能抓到。
前置：PG + control-plane + Vite 已起（`make web`）；`SB_CHROME` 可指定 Chrome 路径，`SB_WEB_URL` / `SB_CDP_PORT` 可覆盖。

## 验收口径

`make check && make test-integration && make e2e` 全绿；任一场景失败时进程非零退出并打印失败断言。
