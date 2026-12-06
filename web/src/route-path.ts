/**
 * 路由的纯函数部分（无 React 依赖，可被 Node 直接单测：web/src/route-path.check.mjs）。
 * 规范与别名表见下方注释。
 */
/** 详情页来源：广场 / 我的 / Agent 治理（原来叫 "all"，语义含糊 → 统一为 governance）。 */
export type From = "plaza" | "mine" | "governance";

export type Page =
  | { kind: "plaza"; tab?: "agents" | "schedules" }
  | { kind: "mine" }
  | { kind: "create" }
  | { kind: "my-approvals" }
  | { kind: "my-memories" }
  | { kind: "detail"; id: string; from: From }
  | { kind: "approvals"; tab: "publish" | "runtime" | "handled" }
  | { kind: "admin-agents" }
  | { kind: "members" }
  | { kind: "channels" }
  | { kind: "models" }
  | { kind: "mcp" }
  | { kind: "audit" }
  | { kind: "my-models" };

/**
 * 路由命名规范（深链唯一来源）：
 *   #/agents                        Agent 广场
 *   #/agents/mine                   我的 Agent
 *   #/agents/new                    创建 Agent
 *   #/agents/:id?from=plaza|mine|governance
 *   #/approvals[/runtime|/handled]  审批中心（缺省 publish=待我审批）
 *   #/me/approvals                  我的申请
 *   #/me/memories                   我的记忆（个人资料/记忆）
 *   #/me/models                     我的模型
 *   #/admin/{agents|members|channels|models|mcp|audit}
 *
 * 约定：全小写、复数名词、无动词（不写 /create、/list）、管理面一律挂在 /admin 下、个人面一律挂在 /me 下。
 */
const DEFAULT: Page = { kind: "plaza", tab: "agents" };

/** 旧链接 → 规范路径（已分享/收藏的地址不能 404）。 */
const LEGACY: Record<string, string> = {
  "/create": "/agents/new",
  "/mine": "/agents/mine",
  "/me": "/me/memories",
  "/me/permissions": "/me/memories",
  "/approvals/mine": "/me/approvals",
  "/governance": "/admin/agents",
  "/models": "/admin/models",
  "/members": "/admin/members",
  "/channels": "/admin/channels",
  "/mcp": "/admin/mcp",
  "/audit": "/admin/audit",
  "/agent": "/agents",
  "/me/api": "/me/models",
  "/triggers": "/agents/schedules",
  "/schedules": "/agents/schedules",
};

/** 页面 → hash 路径（深链与刷新恢复的唯一来源）。 */
export function toHash(p: Page): string {
  switch (p.kind) {
    case "plaza":
      return p.tab === "schedules" ? "#/agents/schedules" : "#/agents";
    case "mine":
      return "#/agents/mine";
    case "create":
      return "#/agents/new";
    case "my-approvals":
      return "#/me/approvals";
    case "my-memories":
      return "#/me/memories";
    case "detail":
      return `#/agents/${encodeURIComponent(p.id)}?from=${p.from}`;
    case "approvals":
      return p.tab === "publish" ? "#/approvals" : `#/approvals/${p.tab}`;
    case "admin-agents":
      return "#/admin/agents";
    case "members":
      return "#/admin/members";
    case "channels":
      return "#/admin/channels";
    case "models":
      return "#/admin/models";
    case "mcp":
      return "#/admin/mcp";
    case "audit":
      return "#/admin/audit";
    case "my-models":
      return "#/me/models";
  }
}

/**
 * 清理路径：去空段、压重复斜杠、去尾斜杠；别名按「小写形式」查表。
 * 注意：**段内大小写要保留**——`/agents/<id>` 里的 ID 是不透明字符串，不能顺手改成小写。
 */
export function normalizePath(path: string): string {
  const parts = path
    .split("/")
    .map((s) => s.trim())
    .filter(Boolean);
  const lowered = "/" + parts.map((p) => p.toLowerCase()).join("/");
  const alias = LEGACY[lowered];
  if (alias) return alias;
  return "/" + parts.join("/");
}

/** hash → 页面；未知路径回落到 Agent 广场（地址栏由 useRoute 归一到规范形式）。 */
export function fromHash(raw: string): Page {
  const hash = raw.replace(/^#/, "");
  const [rawPath, query = ""] = hash.split("?");
  const path = normalizePath(rawPath);
  const parts = path.split("/").filter(Boolean);
  // 匹配用的小写视图；取 ID 时仍用 parts 原值（保留大小写）。
  const seg = parts.map((p) => p.toLowerCase());
  const q = new URLSearchParams(query);

  // 顺序很重要：/agents/new 与 /agents/mine 必须先于 /agents/:id 解析。
  if (seg[0] === "agents" && seg[1] === "new") return { kind: "create" };
  if (seg[0] === "agents" && seg[1] === "mine") return { kind: "mine" };
  // 集市里的定时任务页签：必须先于 /agents/:id 解析（否则 "schedules" 会被当成 Agent ID）。
  if (seg[0] === "agents" && seg[1] === "schedules") return { kind: "plaza", tab: "schedules" };
  if (seg[0] === "agents" && parts[1]) {
    const raw = q.get("from");
    const from: From = raw === "plaza" ? "plaza" : raw === "governance" || raw === "all" ? "governance" : "mine";
    return { kind: "detail", id: decodeURIComponent(parts[1]), from };
  }
  if (seg[0] === "agents") return { kind: "plaza", tab: "agents" };

  if (seg[0] === "me" && seg[1] === "approvals") return { kind: "my-approvals" };
  if (seg[0] === "me" && seg[1] === "memories") return { kind: "my-memories" };
  if (seg[0] === "me" && seg[1] === "models") return { kind: "my-models" };

  if (seg[0] === "approvals") {
    const tab = seg[1] === "runtime" ? "runtime" : seg[1] === "handled" ? "handled" : "publish";
    return { kind: "approvals", tab };
  }

  if (seg[0] === "admin" && seg[1] === "agents") return { kind: "admin-agents" };
  if (seg[0] === "admin" && seg[1] === "members") return { kind: "members" };
  if (seg[0] === "admin" && seg[1] === "channels") return { kind: "channels" };
  if (seg[0] === "admin" && seg[1] === "models") return { kind: "models" };
  if (seg[0] === "admin" && seg[1] === "mcp") return { kind: "mcp" };
  if (seg[0] === "admin" && seg[1] === "audit") return { kind: "audit" };
  return DEFAULT;
}
