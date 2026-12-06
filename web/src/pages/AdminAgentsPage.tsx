import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { Globe, Search } from "../ui/icons";
import { Avatar } from "../ui/avatar";
import { Combobox, ConfirmModal, Empty, ErrBar, Modal, Seg, Spinner, Status, fmtTime } from "../ui/kit";

type Employee = components["schemas"]["Employee"];
type DirectoryMember = components["schemas"]["DirectoryMember"];

const SCOPE_TEXT: Record<string, string> = {
  only_me: "仅自己可见",
  specific: "指定成员",
  team: "本团队",
  all: "全企业公开",
};

/** Agent 治理台：全企业 / 本团队巡检、紧急下线、恢复草稿、收回公开、资产交接。 */
export function AdminAgentsPage({ canAll, onOpen }: { canAll: boolean; onOpen: (id: string) => void }) {
  const invalidate = useInvalidate();
  const [scope, setScope] = useState<"all" | "team">(canAll ? "all" : "team");
  const [q, setQ] = useState("");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");
  const [offline, setOffline] = useState<Employee | null>(null);
  const [reason, setReason] = useState("");
  const [recall, setRecall] = useState<Employee | null>(null);
  const [transfer, setTransfer] = useState<Employee | null>(null);
  const [handoff, setHandoff] = useState<{ from: Employee; to: DirectoryMember } | null>(null);

  const agents = useQuery({
    queryKey: qk.adminAgents(scope),
    queryFn: async () => unwrap(await api.GET("/admin/agents", { params: { query: { scope } } })),
  });
  const directory = useQuery({ queryKey: qk.directory, queryFn: async () => unwrap(await api.GET("/directory/members")) });

  const rows = useMemo(() => {
    const needle = q.trim().toLowerCase();
    return (agents.data ?? []).filter((e) => {
      if (!needle) return true;
      return `${e.display_name ?? ""} ${e.name ?? ""} ${e.owner_name ?? ""} ${e.owner_email ?? ""} ${e.team_name ?? ""}`.toLowerCase().includes(needle);
    });
  }, [agents.data, q]);

  const offlineAgent = async () => {
    if (!offline) return;
    setBusy(offline.id ?? "");
    setErr("");
    const res = await api.POST("/admin/agents/{id}/disable", {
      params: { path: { id: offline.id ?? "" } },
      body: { reason },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setOffline(null);
    setReason("");
    setMsg("已紧急下线");
    invalidate();
  };

  const restoreAgent = async (e: Employee) => {
    setBusy(e.id ?? "");
    setErr("");
    const res = await api.POST("/admin/agents/{id}/restore", { params: { path: { id: e.id ?? "" } } });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg(`已将「${e.display_name}」恢复为草稿`);
    invalidate();
  };

  const recallAgent = async () => {
    if (!recall) return;
    setBusy(recall.id ?? "");
    setErr("");
    const res = await api.PUT("/agents/{id}/access", {
      params: { path: { id: recall.id ?? "" } },
      body: { visibility_scope: "only_me", acl: [] },
    });
    setBusy("");
    setRecall(null);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg("已收回为仅创建者可见");
    invalidate();
  };

  const transferAgent = async (target: DirectoryMember) => {
    if (!transfer) return;
    setBusy(transfer.id ?? "");
    setErr("");
    const res = await api.POST("/admin/agents/{id}/transfer-owner", {
      params: { path: { id: transfer.id ?? "" } },
      body: { new_owner_id: target.id ?? "" },
    });
    setBusy("");
    setTransfer(null);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg(`已交接给 ${target.display_name}`);
    invalidate();
  };

  if (agents.isLoading && !agents.data) return <div className="list"><div className="empty"><Spinner /></div></div>;

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">Agent 治理</div>
          <div className="hint" style={{ marginTop: 2 }}>
            {canAll ? "全企业 Agent 巡检与风控：紧急下线、收回公开、资产交接。" : "本团队 Agent 巡检：只能治理直属下属与归属你团队的资产。"}
          </div>
        </div>
        <div className="page-tools">
          <div className="search">
            <Search size={13} />
            <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索 Agent / 创建人" spellCheck={false} />
          </div>
          <Seg<"all" | "team">
            small
            value={scope}
            onChange={setScope}
            options={canAll ? [{ value: "all", label: "全企业" }, { value: "team", label: "本团队" }] : [{ value: "team", label: "本团队" }]}
          />
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />
      <ErrBar text={agents.error?.message ?? ""} onClose={() => void agents.refetch()} />

      <div className="ledger-strip">
        <div className="ledger"><div className="k">全部 Agent</div><div className="v">{rows.length}</div></div>
        <div className="ledger"><div className="k">已上线</div><div className="v">{rows.filter((e) => e.status === "published").length}</div></div>
        <div className="ledger"><div className="k">待审批</div><div className="v">{rows.filter((e) => e.status === "pending_approval").length}</div></div>
        <div className="ledger"><div className="k">草稿 / 已停用</div><div className="v">{rows.filter((e) => e.status === "draft" || e.status === "disabled").length}</div></div>
      </div>

      <div className="list">
        {rows.length === 0 ? (
          <Empty icon={<Globe size={28} />} title="没有可见的 Agent" hint="切换作用域或换个关键词再试" />
        ) : (
          rows.map((e) => (
            <div className="row" key={e.id}>
              <div className="tile-ic">{e.display_name?.slice(0, 1) ?? "·"}</div>
              <div className="who">
                <div className="name">{e.display_name}</div>
                <div className="sub">
                  <span className="mono">{e.name}</span> · {SCOPE_TEXT[e.visibility_scope ?? "only_me"] ?? e.visibility_scope}
                  {" · "}更新 {fmtTime(e.updated_at) || "—"}
                </div>
              </div>
              <div className="fields">
                <span className="field" title={e.owner_email ?? ""}>
                  <Avatar name={e.owner_name} avatarURL={e.owner_avatar} size={16} />
                  <span className="v">{e.owner_name || "—"}</span>
                </span>
                <span className="field"><span className="k">团队</span><span className="v">{e.team_name || "—"}</span></span>
                <span className="field"><span className="k">渠道</span><span className="v">{e.channel_count ?? 0}</span></span>
                <Status value={e.status} />
              </div>
              <div className="acts">
                <button type="button" className="btn sm" onClick={() => onOpen(e.id ?? "")}>巡检详情</button>
                {e.status === "published" && (
                  <button type="button" className="btn sm danger" onClick={() => setOffline(e)}>紧急下线</button>
                )}
                {e.status === "disabled" && (
                  <button type="button" className="btn sm" disabled={busy === e.id} onClick={() => void restoreAgent(e)}>恢复草稿</button>
                )}
                {(e.visibility_scope as string) !== "only_me" && (
                  <button type="button" className="btn sm" onClick={() => setRecall(e)}>收回公开</button>
                )}
                <button type="button" className="btn sm outline" onClick={() => setTransfer(e)}>交接负责人</button>
              </div>
            </div>
          ))
        )}
      </div>

      {offline && (
        <Modal title={`紧急下线 · ${offline.display_name}`} onClose={() => setOffline(null)} width={460}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setOffline(null)}>取消</button>
              <button type="button" className="btn danger-solid" disabled={busy !== ""} onClick={() => void offlineAgent()}>
                {busy ? <Spinner /> : null}确认下线
              </button>
            </>
          }
        >
          <div className="danger-callout">
            <span aria-hidden="true">⚠</span>
            <div>下线后该 Agent 在 <b className="danger-text">IM 与广场立即不可用</b>，正在进行的会话也会中断；操作会写入审计日志。</div>
          </div>
          <div className="auth-field">
            <label>下线原因</label>
            <input className="inp" value={reason} onChange={(e) => setReason(e.target.value)} placeholder="例如：输出内容不合规" autoFocus />
          </div>
        </Modal>
      )}

      {recall && (
        <ConfirmModal title="收回公开" confirmText="确认收回" danger busy={busy !== ""}
          body={<>把「{recall.display_name}」从 {SCOPE_TEXT[recall.visibility_scope ?? "all"] ?? "公开"} 强制收回为「仅创建者可见」？</>}
          onCancel={() => setRecall(null)} onConfirm={() => void recallAgent()} />
      )}

      {transfer && (
        <Modal title={`交接负责人 · ${transfer.display_name}`} onClose={() => setTransfer(null)} width={520}>
          <div className="hint">仅可交接给激活的管理员或本团队成员。</div>
          <Combobox
            value=""
            options={(directory.data ?? []).filter((m) => m.id !== transfer.owner_id).map((m) => ({
              value: m.id ?? "",
              label: m.display_name ?? "",
              sub: `${m.email ?? ""}${m.team_name ? ` · ${m.team_name}` : ""}`,
            }))}
            placeholder="搜索姓名或邮箱…"
            emptyText="没有可交接的成员"
            onChange={(id) => {
              const target = (directory.data ?? []).find((m) => m.id === id);
              if (target) setHandoff({ from: transfer, to: target });
            }}
          />
        </Modal>
      )}

      {handoff && (
        <ConfirmModal
          title="确认交接所有权"
          body={<>将「<b>{handoff.from.display_name}</b>」的全部所有权交接给「<b>{handoff.to.display_name}</b>」（{handoff.to.email}）。</>}
          warning={<>交接后<b className="danger-text">原创建人将失去编辑与发布权限</b>；新负责人接管全部配置、渠道与版本，操作会写入审计日志。</>}
          confirmText="确认交接"
          danger
          busy={busy !== ""}
          onCancel={() => setHandoff(null)}
          onConfirm={() => { const h = handoff; setHandoff(null); void transferAgent(h.to); }}
        />
      )}
    </>
  );
}
