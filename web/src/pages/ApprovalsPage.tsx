import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { countByStatus, filterByStatus, MINE_TABS, type MineStatus } from "../lib/approvalStatus";
import { useSession } from "../session";
import { Approve, Check, Send } from "../ui/icons";
import { Md } from "../ui/markdown";
import { RemindApprovalModal } from "../components/RemindApprovalModal";
import { HitlFormCard } from "../components/HitlFormCard";
import { parseFormSchema, type FormSchema } from "../lib/hitlForm";
import { Avatar } from "../ui/avatar";
import { ConfirmModal, Empty, ErrBar, Seg, SlideDrawer, Spinner, Status, fmtTime } from "../ui/kit";

type Approval = components["schemas"]["ApprovalRequest"];
type Pending = components["schemas"]["PendingApproval"];
type Employee = components["schemas"]["Employee"];

export type ApprovalTab = "publish" | "runtime" | "handled";

/** 状态数量角标：0 不渲染（避免一排灰 0 噪音）。 */
function CountBadge({ n }: { n: number }) {
  if (!n) return null;
  return <span className="tab-count">{n}</span>;
}

const KIND_LABEL: Record<string, string> = {
  employee_publish: "发布审批",
  channel_bind: "渠道绑定审批",
  access_share: "共享审批",
};

const APPROVE_TEXT: Record<string, string> = {
  employee_publish: "批准并发布",
  channel_bind: "批准并绑定",
  access_share: "批准并公开",
};

const SCOPE_TEXT: Record<string, string> = {
  only_me: "仅自己可见",
  specific: "指定成员",
  team: "本团队共享",
  all: "全企业公开",
};

export function ApprovalsPage({ mode, tab, onTab, badgePublish, badgeRuntime }: {
  mode: "mine" | "review";
  tab: ApprovalTab;
  onTab: (t: ApprovalTab) => void;
  badgePublish: number;
  badgeRuntime: number;
}) {
  const { isEnterpriseAdmin } = useSession();
  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">{mode === "mine" ? "我的申请" : "审批中心"}</div>
          <div className="hint" style={{ marginTop: 2 }}>
            {mode === "mine"
              ? "自己发起的发布、渠道与共享申请；点任意一行看变更快照与审批进度。"
              : "点击任意一行即可查看变更快照、审批时间线并处置；驳回必须填写意见。"}
          </div>
        </div>
      </div>

      {mode === "review" && (
        <div className="bar">
          <Seg<ApprovalTab>
            value={tab}
            onChange={onTab}
            options={[
              { value: "publish", label: <TabLabel text="待我审批" n={badgePublish} /> },
              { value: "runtime", label: <TabLabel text="运行审批" n={badgeRuntime} /> },
              { value: "handled", label: "我已处理" },
            ]}
          />
          <span className="field" title="审批视野由权限与直属关系决定">
            <span className="k">视野</span>
            <span className="v">{isEnterpriseAdmin ? "全企业" : "本团队"}</span>
          </span>
        </div>
      )}

      {mode === "mine" ? <MineList /> : tab === "publish" ? <ReviewList /> : tab === "runtime" ? <RuntimeList /> : <HandledList />}
    </>
  );
}

function TabLabel({ text, n }: { text: string; n: number }) {
  if (!n) return <>{text}</>;
  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
      {text}
      <span className="badge-purple" style={{ marginLeft: 0 }}>
        <i className="pulse-dot" />
        {n}
      </span>
    </span>
  );
}

/* ---------- 我的申请 ---------- */

function MineList() {
  const invalidate = useInvalidate();
  const [status, setStatus] = useState<MineStatus>("pending");
  const [active, setActive] = useState<Approval | null>(null);
  const [cancel, setCancel] = useState<Approval | null>(null);
  const [remind, setRemind] = useState<Approval | null>(null);
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");

  const approvals = useQuery({
    queryKey: qk.myApprovals,
    queryFn: async () => unwrap(await api.GET("/approvals", { params: { query: { scope: "mine" } } })),
  });
  const agents = useQuery({ queryKey: qk.agents("mine"), queryFn: async () => unwrap(await api.GET("/agents", { params: { query: { view: "mine" } } })) });
  const agentName = (id?: string) => (agents.data ?? []).find((e: Employee) => e.id === id)?.display_name ?? id?.slice(0, 8) ?? "—";

  const withdraw = async () => {
    if (!cancel) return;
    setBusy(cancel.id ?? "");
    setErr("");
    const res = await api.POST("/approvals/{id}/cancel", { params: { path: { id: cancel.id ?? "" } } });
    setBusy("");
    setCancel(null);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg("已撤回申请");
    setActive(null);
    invalidate();
  };

  const all = approvals.data ?? [];
  const counts = useMemo(() => countByStatus(all), [approvals.data]);
  const rows = filterByStatus(all, status);

  if (approvals.isLoading && !approvals.data) return <div className="list"><div className="empty"><Spinner /></div></div>;

  return (
    <>
      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />
      <ErrBar text={approvals.error?.message ?? ""} onClose={() => void approvals.refetch()} />

      <div className="bar" style={{ marginBottom: 10 }}>
        <Seg<MineStatus>
          value={status}
          onChange={setStatus}
          options={MINE_TABS.map((t) => ({
            value: t.value,
            label: <span className="seg-count">{t.label}<CountBadge n={counts[t.value]} /></span>,
          }))}
        />
        <span className="hint" style={{ marginLeft: "auto" }}>
          {status === "pending" ? "待审批的申请可以「催促审批」，通过企业 IM 直接私聊审批人" : "只影响这里的展示，不影响审批进度"}
        </span>
      </div>

      {rows.length === 0 ? (
        <div className="list">
          <Empty icon={<Approve size={28} />}
            title={all.length === 0 ? "还没有发起过申请" : `没有${MINE_TABS.find((t) => t.value === status)?.label ?? ""}的申请`}
            hint={all.length === 0 ? "当您没有某项权限时，操作会自动引导提交审批" : "切换到「全部」可以看到所有历史申请"} />
        </div>
      ) : (
        <div className="atable cols7">
          <div className="atable-head">
            <span />
            <span>申请事项</span>
            <span className="c-kind">类型</span>
            <span className="c-applicant">审批人</span>
            <span className="c-sla">提交时间</span>
            <span>状态</span>
            <span>操作</span>
          </div>
          {rows.map((a) => {
            return (
              <div key={a.id} className="atable-row" onClick={() => setActive(a)}>
                <span className="tile-ic">{KIND_LABEL[a.kind ?? ""]?.slice(0, 1) ?? "·"}</span>
                <span className="nm"><b>{targetLabel(a, agentName)}</b></span>
                <span className="c-kind">{KIND_LABEL[a.kind ?? ""] ?? a.kind}</span>
                <span className="c-applicant hint">{a.assignee_name || "企业管理员"}</span>
                <span className="c-sla num">{fmtTime(a.created_at) || "—"}</span>
                <Status value={a.status} />
                <span className="bar" style={{ gap: 6 }} onClick={(ev) => ev.stopPropagation()}>
                  <button type="button" className="btn sm" onClick={(ev) => { ev.stopPropagation(); setActive(a); }}>详情</button>
                  {a.status === "pending" && (
                    <button type="button" className="btn sm outline" title="通过企业 IM 私聊催办审批人"
                      onClick={(ev) => { ev.stopPropagation(); setRemind(a); }}>
                      <Send size={12} />催促审批
                    </button>
                  )}
                </span>
              </div>
            );
          })}
        </div>
      )}

      {active && (
        <SlideDrawer
          title={targetLabel(active, agentName)}
          subtitle={<>{KIND_LABEL[active.kind ?? ""] ?? active.kind} · 审批人 {active.assignee_name || "企业管理员"}</>}
          width={600}
          onClose={() => setActive(null)}
          footer={
            <>
              {active.status === "pending" ? (
                <div className="bar left" style={{ gap: 8 }}>
                  <button type="button" className="btn outline" onClick={() => { setRemind(active); }}>
                    <Send size={12} />催促审批
                  </button>
                  <button type="button" className="btn danger" onClick={() => setCancel(active)}>撤回申请</button>
                </div>
              ) : <span />}
              <button type="button" className="btn outline" onClick={() => setActive(null)}>关闭</button>
            </>
          }
        >
          <DiffView a={active} agentName={agentName} />
          {active.review_comment && <div className="hint">审批意见：{active.review_comment}</div>}
        </SlideDrawer>
      )}

      {remind && (
        <RemindApprovalModal approval={remind}
          title={targetLabel(remind, agentName)}
          onClose={() => { setRemind(null); invalidate(); }} />
      )}

      {cancel && (
        <ConfirmModal title="撤回申请" danger confirmText="确认撤回" busy={busy !== ""}
          body={<>撤回「{KIND_LABEL[cancel.kind ?? ""] ?? cancel.kind} · {targetLabel(cancel, agentName)}」？</>}
          warning={<>撤回后审批人将不再看到该申请{cancel.kind === "employee_publish" ? "，Agent 会退回草稿。" : "。"}</>}
          onCancel={() => setCancel(null)} onConfirm={() => void withdraw()} />
      )}
    </>
  );
}

/* ---------- 待我审批 ---------- */

function ReviewList() {
  const invalidate = useInvalidate();
  const [active, setActive] = useState<Approval | null>(null);
  const [comment, setComment] = useState("");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");
  const [rejectFor, setRejectFor] = useState<Approval | null>(null);

  const approvals = useQuery({
    queryKey: qk.approvals,
    queryFn: async () => unwrap(await api.GET("/approvals", { params: { query: { scope: "todo", status: "pending" } } })),
  });
  const agents = useQuery({ queryKey: qk.agents("all"), queryFn: async () => unwrap(await api.GET("/agents", { params: { query: { view: "all" } } })) });
  const agentName = (id?: string) => (agents.data ?? []).find((e: Employee) => e.id === id)?.display_name ?? id?.slice(0, 8) ?? "—";

  const decide = async (a: Approval, decision: "approve" | "reject") => {
    if (decision === "reject" && !comment.trim()) {
      setErr("驳回申请必须填写审批意见");
      return;
    }
    setBusy(a.id ?? "");
    setErr("");
    setMsg("");
    const res = await api.POST("/admin/approvals/{id}/decide", {
      params: { path: { id: a.id ?? "" } },
      body: { decision, comment: comment.trim() || undefined, version: a.version ?? 0 },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg(decision === "approve" ? (APPROVE_TEXT[a.kind ?? ""] ?? "已批准") : "已驳回");
    setActive(null);
    setComment("");
    invalidate();
  };

  if (approvals.isLoading && !approvals.data) return <div className="list"><div className="empty"><Spinner /></div></div>;

  return (
    <>
      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />
      <ErrBar text={approvals.error?.message ?? ""} onClose={() => void approvals.refetch()} />

      {(approvals.data ?? []).length === 0 ? (
        <div className="list"><Empty icon={<Approve size={28} />} title="没有待处理的审批" hint="成员发起申请后会自动路由到你的直属范围" /></div>
      ) : (
        <div className="atable cols6">
          <div className="atable-head">
            <span />
            <span>申请事项</span>
            <span className="c-kind">类型</span>
            <span className="c-applicant">申请人</span>
            <span className="c-sla">提交时间</span>
            <span>操作</span>
          </div>
          {(approvals.data ?? []).map((a) => {
            return (
              <div key={a.id} className="atable-row"
                onClick={() => { setActive(a); setComment(""); setErr(""); }}>
                <Avatar name={a.applicant_name} avatarURL={a.applicant_avatar} size={26} />
                <span className="nm"><b>{targetLabel(a, agentName)}</b></span>
                <span className="c-kind">{KIND_LABEL[a.kind ?? ""] ?? a.kind}</span>
                <span className="c-applicant hint" title={a.applicant_name ?? ""}>{a.applicant_name ?? "—"}</span>
                <span className="c-sla num">{fmtTime(a.created_at) || "—"}</span>
                <button type="button" className="btn sm" onClick={(ev) => { ev.stopPropagation(); setActive(a); setComment(""); }}>审核</button>
              </div>
            );
          })}
        </div>
      )}

      {active && (
        <SlideDrawer
          title={targetLabel(active, agentName)}
          subtitle={<>{KIND_LABEL[active.kind ?? ""] ?? active.kind} · {active.applicant_name}{typeof (active.payload as Record<string, unknown>)?.["routing_note"] === "string" ? " · " + String((active.payload as Record<string, unknown>)["routing_note"]) : ""}</>}
          width={620}
          onClose={() => setActive(null)}
          footer={
            <>
              <button type="button" className="btn outline left" onClick={() => setActive(null)}>关闭</button>
              <button type="button" className="btn danger" disabled={busy !== ""} onClick={() => {
                if (!comment.trim()) { setErr("驳回申请必须填写审批意见"); return; }
                setRejectFor(active);
              }}>驳回</button>
              <button type="button" className="btn success" disabled={busy !== ""} onClick={() => void decide(active, "approve")}>
                {busy === active.id ? <Spinner /> : <Check size={13} />}
                {APPROVE_TEXT[active.kind ?? ""] ?? "批准并生效"}
              </button>
            </>
          }
        >
          <ErrBar text={err} onClose={() => setErr("")} />
          <div className="split" style={{ gap: 14 }}>
            <div className="stack" style={{ gap: 10 }}>
              <DiffView a={active} agentName={agentName} />
              <div className="auth-field">
                <label>审批意见<span className="req-note">驳回必填</span></label>
                <input className="inp" value={comment} onChange={(e) => setComment(e.target.value)}
                  placeholder="填写审批意见，或点下方快捷短语" />
              </div>
              <div className="pill-row">
                {["符合规范，同意", "请补充说明后重提", "已与申请人确认"].map((qq) => (
                  <button key={qq} type="button" className="tag" onClick={() => setComment(qq)}>{qq}</button>
                ))}
              </div>
            </div>
          </div>
        </SlideDrawer>
      )}

      {rejectFor && (
        <ConfirmModal
          title="驳回申请"
          body={<>确认驳回「{rejectFor.applicant_name}」的「{targetLabel(rejectFor, agentName)}」申请？</>}
          warning={<>驳回后<b className="danger-text">流程立即终止</b>，申请人需重新发起；审批意见会一并通知申请人。</>}
          confirmText="确认驳回"
          danger
          busy={busy !== ""}
          onCancel={() => setRejectFor(null)}
          onConfirm={() => { const t = rejectFor; setRejectFor(null); void decide(t, "reject"); }}
        />
      )}

    </>
  );
}

function DiffView({ a, agentName }: {
  a: Approval;
  agentName: (id?: string) => string;
}) {
  const payload = (a.payload ?? {}) as Record<string, unknown>;
  const diff = (payload["diff"] ?? {}) as { before?: Record<string, unknown>; after?: Record<string, unknown> };
  const after = (diff.after ?? {}) as Record<string, unknown>;
  const before = (diff.before ?? {}) as Record<string, unknown>;
  const rows: { k: string; from: string; to: string }[] = [];
  switch (a.kind) {
    case "employee_publish": {
      rows.push({ k: "版本", from: "草稿", to: `v${String(payload["version"] ?? after["version"] ?? "1")}` });
      rows.push({ k: "Agent", from: "未上线", to: agentName(a.target_id) });
      const kb = (payload["knowledge"] ?? []) as { name?: string; chars?: number }[];
      const kbChars = kb.reduce((n, k) => n + (k.chars ?? 0), 0);
      rows.push({ k: "知识库", from: "—", to: kb.length ? `${kb.length} 份 · ${kbChars.toLocaleString()} 字` : "未接入" });
      break;
    }
    case "channel_bind": {
      const ids = (after["channel_ids"] ?? []) as unknown[];
      rows.push({ k: "渠道绑定", from: "0 个", to: `${ids.length} 个` });
      break;
    }
    case "access_share":
      rows.push({ k: "可见范围", from: SCOPE_TEXT[String(before["visibility_scope"] ?? "only_me")] ?? "仅自己可见", to: SCOPE_TEXT[String(after["visibility_scope"] ?? "")] ?? String(after["visibility_scope"] ?? "") });
      break;
  }
  const reason = String(after["reason"] ?? after["comment"] ?? "");
  return (
    <div className="card" style={{ borderColor: "var(--line-2)" }}>
      <div className="card-b" style={{ gap: 6 }}>
        <div className="group-head" style={{ padding: 0 }}><span className="t">变更快照</span></div>
        {rows.map((r) => (
          <div key={r.k} className="kv">
            <span style={{ minWidth: 66 }}>{r.k}</span>
            <b>{r.from}</b><span className="null">→</span><b>{r.to}</b>
          </div>
        ))}
        {(payload["knowledge"] as { name?: string }[] | undefined)?.length ? (
          <div className="hint">引用资料：{(payload["knowledge"] as { name?: string }[]).map((k) => k.name).filter(Boolean).join("、")}</div>
        ) : null}
        {reason && <div className="hint">申请理由：{reason}</div>}
      </div>
    </div>
  );
}

/* ---------- 我已处理 ---------- */

function HandledList() {
  const [active, setActive] = useState<Approval | null>(null);
  const approvals = useQuery({
    queryKey: ["approvals", "handled"],
    queryFn: async () => unwrap(await api.GET("/approvals", { params: { query: { scope: "handled" } } })),
  });
  const agents = useQuery({ queryKey: qk.agents("all"), queryFn: async () => unwrap(await api.GET("/agents", { params: { query: { view: "all" } } })) });
  const agentName = (id?: string) => (agents.data ?? []).find((e: Employee) => e.id === id)?.display_name ?? id?.slice(0, 8) ?? "—";

  if (approvals.isLoading && !approvals.data) return <div className="list"><div className="empty"><Spinner /></div></div>;

  return (
    <>
      <ErrBar text={approvals.error?.message ?? ""} onClose={() => void approvals.refetch()} />
      {(approvals.data ?? []).length === 0 ? (
        <div className="list"><Empty icon={<Approve size={28} />} title="还没有处理记录" hint="处理过的审批会留在这里，附带意见与时间" /></div>
      ) : (
        <div className="atable cols7">
          <div className="atable-head">
            <span />
            <span>申请事项</span>
            <span className="c-kind">类型</span>
            <span className="c-applicant">申请人</span>
            <span className="c-sla">处理时间</span>
            <span>结果</span>
            <span>操作</span>
          </div>
          {(approvals.data ?? []).map((a) => (
            <div key={a.id} className="atable-row" onClick={() => setActive(a)}>
              <Avatar name={a.applicant_name} avatarURL={a.applicant_avatar} size={26} />
              <span className="nm">
                <b>{targetLabel(a, agentName)}</b>
                {a.review_comment && <span className="hint" style={{ marginLeft: 8 }}>· {a.review_comment}</span>}
              </span>
              <span className="c-kind">{KIND_LABEL[a.kind ?? ""] ?? a.kind}</span>
              <span className="c-applicant hint">{a.applicant_name ?? "—"}</span>
              <span className="c-sla num">{fmtTime(a.reviewed_at) || fmtTime(a.created_at)}</span>
              <Status value={a.status} />
              <button type="button" className="btn sm" onClick={(ev) => { ev.stopPropagation(); setActive(a); }}>详情</button>
            </div>
          ))}
        </div>
      )}

      {active && (
        <SlideDrawer
          title={targetLabel(active, agentName)}
          subtitle={<>{KIND_LABEL[active.kind ?? ""] ?? active.kind} · {active.applicant_name} · {active.status === "approved" ? "已通过" : active.status === "rejected" ? "已驳回" : "已撤回"}</>}
          width={600}
          onClose={() => setActive(null)}
          footer={<button type="button" className="btn outline" onClick={() => setActive(null)}>关闭</button>}
        >
          <DiffView a={active} agentName={agentName} />
          {active.review_comment && <div className="hint">审批意见：{active.review_comment}</div>}
        </SlideDrawer>
      )}
    </>
  );
}

/* ---------- 运行审批 ---------- */

function RuntimeList() {
  const invalidate = useInvalidate();
  const [active, setActive] = useState<Pending | null>(null);
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");
  const pending = useQuery({ queryKey: qk.pendingRuns, queryFn: async () => unwrap(await api.GET("/runs/pending-approvals")) });

  /** form_input 提交：校验在 HitlFormCard 内完成；失败保留卡片（服务端不消耗 pending）。 */
  const submitForm = async (p: Pending, json: string) => {
    setBusy(p.task_id ?? "");
    setErr("");
    const res = await api.POST("/runs/{id}/resume", {
      params: { path: { id: p.run_id ?? "" } },
      body: { task_id: p.task_id ?? "", decision: json },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg("已提交表单，Agent 将继续执行");
    setActive(null);
    invalidate();
  };

  const decide = async (p: Pending, decision: "approve" | "deny") => {
    setBusy(p.task_id ?? "");
    setErr("");
    const res = await api.POST("/runs/{id}/resume", {
      params: { path: { id: p.run_id ?? "" } },
      body: { task_id: p.task_id ?? "", decision },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg(decision === "approve" ? "已批准，Agent 将继续执行" : "已拒绝，本次执行终止");
    setActive(null);
    invalidate();
  };

  if (pending.isLoading && !pending.data) return <div className="list"><div className="empty"><Spinner /></div></div>;

  return (
    <>
      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />
      {(pending.data ?? []).length === 0 ? (
        <div className="list"><Empty icon={<Approve size={28} />} title="没有等待确认的运行" hint="Agent 执行敏感写操作并开启人工审批时会出现在这里" /></div>
      ) : (
        <div className="atable">
          <div className="atable-head">
            <span />
            <span>待确认事项</span>
            <span className="c-kind">节点</span>
            <span className="c-applicant">Agent</span>
            <span>状态</span>
            <span className="c-sla">截止时间</span>
            <span>风险</span>
            <span>操作</span>
          </div>
          {(pending.data ?? []).map((p) => (
            <div key={p.id ?? p.task_id} className="atable-row riskbar risk-medium" onClick={() => setActive(p)}>
              <span className="tile-ic">{(p.employee_name ?? "·").slice(0, 1)}</span>
              <span className="nm"><b>{p.title || "人工确认"}</b></span>
              <span className="c-kind mono">{p.node_id ?? "—"}</span>
              <span className="c-applicant hint">{p.employee_name ?? "—"}</span>
              <Status value="paused" />
              <span className="c-sla num">{p.deadline ? fmtTime(p.deadline) : "—"}</span>
              <span className="field" style={{ height: 22, fontSize: 12, padding: "0 7px", justifySelf: "start" }}>中风险</span>
              <button type="button" className="btn sm" onClick={(ev) => { ev.stopPropagation(); setActive(p); }}>审核</button>
            </div>
          ))}
        </div>
      )}

      {active && formOf(active) ? (
        <SlideDrawer
          title={active.title || "需要填写表单"}
          subtitle={<>{active.employee_name ?? "Agent"} · 节点 {active.node_id ?? "—"} · 截止 {active.deadline ? fmtTime(active.deadline) : "—"}</>}
          width={560}
          onClose={() => setActive(null)}
          footer={<button type="button" className="btn outline left" onClick={() => setActive(null)}>关闭</button>}
        >
          <ErrBar text={err} onClose={() => setErr("")} />
          <HitlFormCard schema={formOf(active)!} submitting={busy !== ""}
            onSubmit={(json) => void submitForm(active, json)} />
          <div className="hint">提交后会校验必填项；缺必填不会消耗这张待办，补填后可重新提交。</div>
        </SlideDrawer>
      ) : active && (
        <SlideDrawer
          title={active.title || "人工确认"}
          subtitle={<>{active.employee_name ?? "Agent"} · 节点 {active.node_id ?? "—"} · 截止 {active.deadline ? fmtTime(active.deadline) : "—"}</>}
          width={560}
          onClose={() => setActive(null)}
          footer={
            <>
              <button type="button" className="btn outline left" onClick={() => setActive(null)}>关闭</button>
              <button type="button" className="btn danger" disabled={busy !== ""} onClick={() => void decide(active, "deny")}>拒绝</button>
              <button type="button" className="btn success" disabled={busy !== ""} onClick={() => void decide(active, "approve")}>
                {busy === active.task_id ? <Spinner /> : <Check size={13} />}批准并继续执行
              </button>
            </>
          }
        >
          <ErrBar text={err} onClose={() => setErr("")} />
          <div className="card" style={{ borderColor: "var(--line-2)" }}>
            <div className="card-b" style={{ gap: 8 }}>
              <div className="group-head" style={{ padding: 0 }}><span className="t">Agent 请求继续执行</span></div>
              <Md text={active.body || "该节点需要人工确认后才能继续。"} className="answer" />
              <div className="kv"><span>运行</span><b className="mono">{active.run_id?.slice(0, 12)}</b></div>
              <div className="kv"><span>任务</span><b className="mono">{active.task_id}</b></div>
            </div>
          </div>
          <div className="hint">批准后 Agent 会从该节点继续执行；拒绝会立即终止本次运行，两者都会写入审计。</div>
        </SlideDrawer>
      )}
    </>
  );
}

/* ---------- helpers ---------- */

/** formOf：把 form_input 待办的 payload 解析成表单（不是表单 → null，走审批文案）。 */
function formOf(p: Pending): FormSchema | null {
  if (p.interaction_kind !== "form_input") return null;
  return parseFormSchema(p.payload);
}

function payloadOf(a: Approval): Record<string, unknown> {
  return (a.payload ?? {}) as Record<string, unknown>;
}

function targetLabel(a: Approval, agentName: (id?: string) => string): string {
  const p = payloadOf(a);
  switch (a.kind) {
    case "access_share":
      return `${agentName(a.target_id)} · ${SCOPE_TEXT[String(p["visibility_scope"] ?? "")] ?? "共享"}`;
    case "channel_bind": {
      const ids = (p["channel_ids"] ?? []) as unknown[];
      return `${agentName(a.target_id)} · 绑定 ${ids.length} 个渠道`;
    }
    default:
      return agentName(a.target_id);
  }
}

