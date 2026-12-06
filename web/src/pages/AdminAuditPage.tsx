import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api/client";
import { qk, unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { Ledger, Search } from "../ui/icons";
import { Empty, ErrBar, Seg, Spinner } from "../ui/kit";

type Audit = components["schemas"]["AuditEntry"];
type DirectoryMember = components["schemas"]["DirectoryMember"];

const ACTION_LABEL: Record<string, string> = {
  "employee.access.update": "共享范围变更",
  "employee.favorite.update": "收藏",
  "employee.owner.transfer": "资产交接",
  "employee.disable": "紧急下线",
  "employee.restore": "恢复草稿",
  "approval.applied": "审批生效",
  "approval.cancel": "撤回申请",
  "approval.transfer": "转交审批",
  "approval.escalated": "审批自动升级",
  "approval.sla.escalated": "审批 SLA 超时升级",
  "member.permissions.update": "权限开关变更",
  "member.manager.update": "直属变更",
  "member.team.update": "分组变更",
  "member.profile.update": "资料更新",
  "member.name.update": "真实姓名变更",
  "employee.delete": "删除 Agent",
  "policy.permissions.update": "策略变更",
  "auth.login": "登录",
  "auth.register": "注册",
  "auth.password.change": "修改密码",
  "member.create": "创建成员",
  "member.roles.update": "角色变更",
  "member.status.update": "账号状态",
  "employee.create": "创建 Agent",
  "employee.basic.save": "保存配置",
  "employee.channels.bind": "绑定渠道",
  "employee.dsl.save": "保存编排",
  "approval.submit": "提交审批",
  "approval.decide": "审批决策",
  "employee.publish": "发布上线",
};

const FILTERS = ["all", "auth.login", "member.roles.update", "approval.decide", "approval.submit"] as const;
type Filter = (typeof FILTERS)[number];

function stamp(iso?: string) {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const p = (n: number) => String(n).padStart(2, "0");
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

export function AdminAuditPage() {
  const [filter, setFilter] = useState<Filter>("all");
  const [q, setQ] = useState("");
  const audit = useQuery({
    queryKey: qk.audit(filter),
    queryFn: async () => unwrap(await api.GET("/audit", { params: { query: { limit: 200, ...(filter === "all" ? {} : { action: filter }) } } })),
  });
  const directory = useQuery({ queryKey: qk.directory, queryFn: async () => unwrap(await api.GET("/directory/members")) });
  const data = audit.data;
  const error = audit.error;
  const needle = q.trim().toLowerCase();
  const rows = useMemo(() => (data ?? []).filter((a) => !needle
    || nameOf(a).toLowerCase().includes(needle)
    || (a.action ?? "").toLowerCase().includes(needle)
    || (ACTION_LABEL[a.action ?? ""] ?? "").toLowerCase().includes(needle)
    || (a.resource_type ?? "").toLowerCase().includes(needle)
    || (a.resource_id ?? "").toLowerCase().includes(needle)), [data, needle]);

  const nameOf = (a: Audit) => {
    if (a.actor_name) return a.actor_name;
    if (!a.actor_id) return "系统";
    const m = (directory.data ?? []).find((x: DirectoryMember) => x.id === a.actor_id);
    return m?.display_name ?? a.actor_id.slice(0, 8);
  };

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">审计日志</div>
          <div className="hint" style={{ marginTop: 2 }}>登录、权限变更、审批决策与 Agent 发布都会留痕，不可关闭。</div>
        </div>
      </div>

      <div className="toolbar">
        <div className="search">
          <Search size={14} />
          <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索操作人 / 动作 / 资源" spellCheck={false} />
        </div>
        <div className="spacer" />
        <div className="tb-group">
          <Seg<Filter>
            small
            value={filter}
            onChange={setFilter}
            options={[
              { value: "all", label: "全部" },
              { value: "auth.login", label: "登录" },
              { value: "member.roles.update", label: "角色变更" },
              { value: "approval.decide", label: "审批决策" },
              { value: "approval.submit", label: "提交审批" },
            ]}
          />
        </div>
      </div>

      <ErrBar text={error?.message ?? ""} onClose={() => void audit.refetch()} />

      {audit.isLoading && !data ? (
        <div className="list"><div className="empty"><Spinner /></div></div>
      ) : (
        <div className="list" style={{ overflowX: "auto" }}>
          {rows.length === 0 ? (
            <Empty icon={<Ledger size={28} />} title="没有审计记录" hint="更换筛选条件再试一次" />
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th style={{ width: 150 }}>时间</th>
                  <th style={{ width: 120 }}>操作人</th>
                  <th>动作</th>
                  <th>目标资源</th>
                  <th>详情</th>
                  <th style={{ width: 80 }} className="right">结果</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((a: Audit) => (
                  <tr key={a.id}>
                    <td className="mono" style={{ color: "var(--muted)" }}>{stamp(a.occurred_at)}</td>
                    <td>{nameOf(a)}</td>
                    <td>{ACTION_LABEL[a.action ?? ""] ?? a.action}</td>
                    <td className="mono" style={{ color: "var(--muted)" }}>{a.resource_type ?? "—"}{a.resource_id ? ` · ${a.resource_id.slice(0, 8)}` : ""}</td>
                    <td className="hint" style={{ maxWidth: 320 }}>{detailText(a.detail)}</td>
                    <td className="right">
                      <span className={"st " + (a.decision === "allow" || a.decision === "approve" ? "ok" : a.decision === "reject" || a.decision === "deny" ? "bad" : "")}>
                        <i />{a.decision === "allow" ? "通过" : a.decision === "reject" ? "驳回" : a.decision === "approve" ? "批准" : a.decision ?? "记录"}
                      </span>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
    </>
  );
}

/** 把 detail 里的关键字段翻译成一句可读中文。 */
function detailText(detail?: Record<string, unknown>): string {
  if (!detail) return "—";
  const d = detail as Record<string, unknown>;
  const parts: string[] = [];
  if (typeof d.before_name === "string" && typeof d.after_name === "string") parts.push(`姓名 ${d.before_name} → ${d.after_name}`);
  if (typeof d.before_team === "string" && typeof d.after_team === "string") parts.push(`分组 ${d.before_team || "未分组"} → ${d.after_team || "未分组"}`);
  if (typeof d.reason === "string" && d.reason) parts.push(`原因：${d.reason}`);
  if (typeof d.comment === "string" && d.comment) parts.push(`意见：${d.comment}`);
  if (typeof d.scope === "string") parts.push(`可见范围：${d.scope}`);
  if (typeof d.count === "number") parts.push(`条数：${d.count}`);
  if (typeof d.favorited === "boolean") parts.push(d.favorited ? "已收藏" : "取消收藏");
  if (typeof d.version === "number") parts.push(`版本 v${d.version}`);
  if (typeof d.perm_epoch === "number") parts.push(`权限版本 v${d.perm_epoch}`);
  if (Array.isArray(d.roles)) parts.push(`角色：${(d.roles as string[]).join("/")}`);
  if (d.before && d.after && typeof d.before === "object") {
    const before = d.before as Record<string, unknown>;
    const after = d.after as Record<string, unknown>;
    const changed = Object.keys(after).filter((k) => JSON.stringify(before[k]) !== JSON.stringify(after[k]) && k !== "diff" && k !== "routing_note");
    if (changed.length) parts.push(`变更字段：${changed.slice(0, 4).join("、")}`);
  }
  return parts.length ? parts.join(" · ") : "—";
}
