import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { Bolt, Check, Clock, Copy, Search, Trash, Users } from "../ui/icons";
import { ConfirmModal, Empty, ErrBar, Modal, Req, Spinner, Switch, fmtTime } from "../ui/kit";
import { showAlert } from "../ui/alert";

type Sc = components["schemas"]["AgentSchedule"];
type Emp = components["schemas"]["Employee"];

/**
 * 定时任务面板：嵌在「Agent 集市」的定时任务页签里（不再是独立页面）。
 * 两个子页签：广场（别人公开的模板，复制即用）/ 我的任务（我创建的，可发布到广场）。
 */
export function SchedulesPanel() {
  const [tab, setTab] = useState<"mine" | "plaza">("plaza");
  const [q, setQ] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");
  const [busy, setBusy] = useState("");
  const [cloneFor, setCloneFor] = useState<Sc | null>(null);
  const [target, setTarget] = useState("");
  const [confirmDel, setConfirmDel] = useState<Sc | null>(null);

  const mine = useQuery({ queryKey: ["schedules", "mine"], queryFn: async () => unwrap(await api.GET("/schedules")) });
  const plaza = useQuery({ queryKey: ["schedules", "plaza"], queryFn: async () => unwrap(await api.GET("/schedules/plaza")) });
  const agents = useQuery({
    queryKey: qk.agents("mine"),
    queryFn: async () => unwrap(await api.GET("/agents", { params: { query: { view: "mine" } } })),
  });

  const agentName = useMemo(() => {
    const m = new Map<string, string>();
    for (const a of (agents.data ?? []) as Emp[]) m.set(a.id ?? "", a.display_name || a.name || "");
    return m;
  }, [agents.data]);

  const list = tab === "mine" ? mine.data ?? [] : plaza.data ?? [];
  const needle = q.trim().toLowerCase();
  const shown = list.filter((s) => !needle
    || (s.title ?? "").toLowerCase().includes(needle)
    || (s.prompt ?? "").toLowerCase().includes(needle)
    || (agentName.get(s.employee_id ?? "") ?? "").toLowerCase().includes(needle));

  const publish = async (s: Sc, on: boolean) => {
    setBusy(s.id ?? ""); setErr(""); setMsg("");
    const res = await api.PUT("/schedules/{id}/visibility", {
      params: { path: { id: s.id ?? "" } }, body: { visibility: on ? "public" : "private" },
    });
    setBusy("");
    if (res.error) { const m = errText(res.error); setErr(m); showAlert(m, "无法修改公开状态"); return; }
    setMsg(on ? "已发布到广场，其他成员可复制到自己的 Agent" : "已从广场下线");
    void mine.refetch(); void plaza.refetch();
  };

  const clone = async () => {
    if (!cloneFor?.id || !target) { setErr("先选择一个你自己的 Agent"); return; }
    setBusy(cloneFor.id);
    const res = await api.POST("/schedules/{id}/clone", {
      params: { path: { id: cloneFor.id } }, body: { employee_id: target },
    });
    setBusy("");
    if (res.error) { const m = errText(res.error); setErr(m); showAlert(m, "无法复制任务"); return; }
    setCloneFor(null); setTarget("");
    setMsg("已复制到我的 Agent（默认私有，可在「我的任务」里发布或删除）");
    void mine.refetch();
  };

  const del = async () => {
    if (!confirmDel?.id) return;
    setBusy(confirmDel.id);
    const res = await api.DELETE("/schedules/{id}", { params: { path: { id: confirmDel.id } } });
    setBusy(""); setConfirmDel(null);
    if (res.error) { const m = errText(res.error); setErr(m); showAlert(m, "无法删除任务"); return; }
    setMsg("任务已删除");
    void mine.refetch(); void plaza.refetch();
  };

  return (
    <>
      <div className="toolbar">
        <div className="search">
          <Search size={14} />
          <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索任务标题 / 提示词 / Agent" spellCheck={false} />
        </div>
        <div className="spacer" />
        <div className="tb-group">
          <div className="seg sm">
            <button type="button" className={tab === "plaza" ? "on" : ""} onClick={() => setTab("plaza")}>
              定时任务广场 · {plaza.data?.length ?? 0}
            </button>
            <button type="button" className={tab === "mine" ? "on" : ""} onClick={() => setTab("mine")}>
              我的任务 · {mine.data?.length ?? 0}
            </button>
          </div>
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />

      <div className="list">
        {(tab === "mine" ? mine.isLoading : plaza.isLoading) ? (
          <div className="empty"><Spinner /></div>
        ) : shown.length === 0 ? (
          <Empty
            icon={<Clock size={26} />}
            title={tab === "mine" ? "还没有定时任务" : "广场还没有公开任务"}
            hint={tab === "mine"
              ? "从「定时任务广场」复制一个公开任务到自己的 Agent；复制后在这里管理、发布或删除"
              : "把自己的任务发布到广场（开关「公开到广场」），别人就能一键复制到自己的 Agent"}
          />
        ) : (
          shown.map((s) => {
            const isMine = tab === "mine";
            return (
              <div className="row" key={s.id} style={{ minHeight: 56 }}>
                <div className="who">
                  <span className="ic"><Clock size={14} /></span>
                  <div style={{ minWidth: 0 }}>
                    <div className="bar" style={{ gap: 6 }}>
                      <b className="nm">{s.title || "未命名任务"}</b>
                      <span className="mono tag">{s.cron}</span>
                      <span className="tag">{s.timezone || "UTC"}</span>
                      {isMine && s.visibility === "public" && <span className="st ok"><i />广场可见</span>}
                      {s.status !== "enabled" && <span className="st bad"><i />{s.status}</span>}
                    </div>
                    <div className="sub">
                      {isMine ? `Agent：${agentName.get(s.employee_id ?? "") || s.employee_id?.slice(0, 8)}` : "公开任务"}
                      {" · 下次 "}
                      {s.next_run_at ? new Date(s.next_run_at).toLocaleString("zh-CN", { hour12: false }) : "—"}
                      {(s.prompt ?? "").trim() ? ` · ${(s.prompt ?? "").slice(0, 40)}` : ""}
                      {s.last_error ? ` · 失败：${s.last_error.slice(0, 24)}` : ""}
                    </div>
                  </div>
                </div>
                <div className="acts">
                  {isMine ? (
                    <>
                      <span className="hint">公开到广场</span>
                      <Switch on={s.visibility === "public"} disabled={busy === s.id}
                        label="公开到广场" onToggle={() => void publish(s, s.visibility !== "public")} />
                      <button type="button" className="btn sm danger" disabled={busy === s.id} onClick={() => setConfirmDel(s)}>
                        <Trash size={12} />
                      </button>
                    </>
                  ) : (
                    <button type="button" className="btn primary sm" disabled={busy === s.id}
                      onClick={() => { setCloneFor(s); setTarget(""); }}>
                      <Copy size={12} />复制到我的 Agent
                    </button>
                  )}
                </div>
              </div>
            );
          })
        )}
      </div>

      {cloneFor && (
        <Modal title="复制到我的 Agent" onClose={() => setCloneFor(null)} width={520}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setCloneFor(null)}>取消</button>
              <button type="button" className="btn primary" disabled={Boolean(busy)} onClick={() => void clone()}>
                {busy ? <Spinner /> : <Check size={13} />}复制并启用
              </button>
            </>
          }
        >
          <div className="stack" style={{ gap: 10 }}>
            <ErrBar text={err} onClose={() => setErr("")} />
            <div className="hint">
              复制 <b>{cloneFor.title || "未命名任务"}</b> 的 cron（<span className="mono">{cloneFor.cron}</span>）、时区与提示词；
              运行落在你选的 Agent 上，归属与审计都记在你名下，原任务后续变化不会影响副本。
            </div>
            <div className="editor">
              <label>目标 Agent <Req /></label>
              <select className="inp" value={target} onChange={(e) => setTarget(e.target.value)}>
                <option value="">选择一个我有编辑权的 Agent…</option>
                {((agents.data ?? []) as Emp[]).map((a) => (
                  <option key={a.id} value={a.id}>{a.display_name || a.name}</option>
                ))}
              </select>
            </div>
            <div className="hint"><Users size={12} /> 只能复制到自己是创建者的 Agent；需要别人的 Agent 请先走资产交接。</div>
          </div>
        </Modal>
      )}

      {confirmDel && (
        <ConfirmModal
          title="删除定时任务"
          danger
          warning={<span>删除后不再触发；已产生的历史运行记录会保留。</span>}
          body={<span><b>{confirmDel.title || confirmDel.cron}</b>（{confirmDel.cron}）{confirmDel.visibility === "public" ? "，同时会从广场下线" : ""}</span>}
          confirmText="删除"
          onCancel={() => setConfirmDel(null)}
          onConfirm={() => void del()}
        />
      )}


      {(mine.error || plaza.error) && (
        <div className="hint" style={{ marginTop: 8 }}>
          <Bolt size={12} /> {errText(mine.error ?? plaza.error)} · {fmtTime(new Date().toISOString())}
        </div>
      )}
    </>
  );
}
