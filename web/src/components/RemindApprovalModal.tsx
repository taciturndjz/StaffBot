import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { Alert, Check, Send } from "../ui/icons";
import { Avatar } from "../ui/avatar";
import { ErrBar, Modal, Spinner } from "../ui/kit";

type Approval = components["schemas"]["ApprovalRequest"];
type RemindCandidate = components["schemas"]["RemindCandidate"];
type RemindResult = components["schemas"]["RemindResult"];

const ROLE_TEXT: Record<string, string> = {
  enterprise_admin: "企业管理员",
  admin: "团队管理员",
  member: "成员",
};

const KIND_LABEL: Record<string, string> = {
  employee_publish: "发布审批",
  channel_bind: "渠道绑定审批",
  access_share: "共享审批",
};

const cooldownText = (sec?: number) => `${Math.max(1, Math.ceil((sec ?? 0) / 60))} 分钟后可再次催办`;

/**
 * 催促审批弹窗：候选人**全部由后端算**（当前步骤 + 权限矩阵），前端只负责选人与展示结果。
 * 未绑定 IM / 冷却中 / 发送失败都要逐条说清楚 —— 静默丢弃等于骗用户「催过了」。
 */
export function RemindApprovalModal({
  approval, title, onClose,
}: {
  approval: Approval;
  title: string;
  onClose: () => void;
}) {
  const [picked, setPicked] = useState<string[]>([]);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [result, setResult] = useState<RemindResult | null>(null);
  const id = approval.id ?? "";

  const candidates = useQuery({
    queryKey: qk.remindCandidates(id),
    queryFn: async () => (await unwrap(await api.GET("/approvals/{id}/remind-candidates", { params: { path: { id } } }))).candidates ?? [],
  });
  const list: RemindCandidate[] = candidates.data ?? [];

  // 默认勾选所有「未在冷却期」的候选人；冷却中的置灰不可选。
  useEffect(() => {
    if (!candidates.data) return;
    setPicked(candidates.data.filter((c) => (c.cooldown_remaining_sec ?? 0) === 0).map((c) => c.member_id));
  }, [candidates.data]);

  const toggle = (cid: string) =>
    setPicked((prev) => (prev.includes(cid) ? prev.filter((x) => x !== cid) : [...prev, cid]));

  const send = async () => {
    setBusy("send");
    setErr("");
    setResult(null);
    const res = await api.POST("/approvals/{id}/remind", {
      params: { path: { id } },
      body: { approver_ids: picked, note: note.trim() || undefined },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setResult(res.data ?? null);
    setNote("");
    // 已送达的人立刻从勾选里移除（否则按钮会停在「N 人」诱导重复点击，虽然冷却会拦）。
    const sentIDs = new Set((res.data?.sent ?? []).map((s) => s.member_id));
    setPicked((prev) => prev.filter((id) => !sentIDs.has(id)));
    // 刷新冷却状态：刚发过的人 10 分钟内不可再催。
    await candidates.refetch();
  };

  return (
    <Modal
      title="催促审批"
      onClose={onClose}
      width={640}
      footer={
        <>
          <button type="button" className="btn outline" onClick={onClose}>关闭</button>
          <button type="button" className="btn primary" disabled={busy !== "" || picked.length === 0}
            onClick={() => void send()}>
            {busy === "send" ? <Spinner /> : <Send size={13} />}
            发送到 IM（{picked.length} 人）
          </button>
        </>
      }
    >
      <div className="stack" style={{ gap: 10 }}>
        <div className="callout" style={{ background: "var(--accent-soft)", color: "var(--accent)" }}>
          <Alert size={14} />
          <div>
            将通过企业 IM 向所选审批人发送催办消息（<b>可多选，任意一人通过即可</b>）。
            对方未绑定 IM 会如实失败，不会改走群发或服务账号。
          </div>
        </div>

        <div className="hint">申请事项：<b>{title}</b> · {KIND_LABEL[approval.kind ?? ""] ?? approval.kind}</div>

        {candidates.isLoading ? (
          <div className="empty" style={{ padding: "14px 0" }}><Spinner /></div>
        ) : candidates.error ? (
          <ErrBar text={errText(candidates.error)} onClose={() => void candidates.refetch()} />
        ) : list.length === 0 ? (
          <div className="hint">这一步没有可催办的审批人（可能都未开通审批权限）。</div>
        ) : (
          <div className="kb-docs" style={{ maxHeight: 260 }}>
            {list.map((c) => {
              const cooling = (c.cooldown_remaining_sec ?? 0) > 0;
              const on = picked.includes(c.member_id);
              return (
                <button key={c.member_id} type="button" disabled={cooling}
                  className={"kb-doc" + (on ? " on" : "")} style={cooling ? { opacity: .55 } : undefined}
                  onClick={() => toggle(c.member_id)}>
                  <span className="ck">{on ? <Check size={12} /> : null}</span>
                  <Avatar name={c.name} size={20} />
                  <span className="kb-main">
                    <b>{c.name}<span className="tag" style={{ marginLeft: 6 }}>{ROLE_TEXT[c.role ?? ""] ?? c.role}</span>
                      {c.team_name ? <span className="hint" style={{ marginLeft: 6 }}>{c.team_name}</span> : null}
                    </b>
                    <span className="hint">
                      {cooling
                        ? cooldownText(c.cooldown_remaining_sec)
                        : c.im_bound
                          ? "已绑定 IM · 可催办"
                          : (c.binding_note || "未绑定 IM")}
                    </span>
                  </span>
                  {!c.im_bound && !cooling && <span className="st wait"><i />未绑定</span>}
                </button>
              );
            })}
          </div>
        )}

        <div className="field-stack">
          <label>催办附言 <span className="hint">可选，≤120 字</span></label>
          <input className="inp" value={note} maxLength={120}
            onChange={(e) => setNote(e.target.value)}
            placeholder="可选：补充说明紧急原因，如“今天下午发布需要”" />
          <span className="hint" style={{ textAlign: "right" }}>{note.length}/120</span>
        </div>

        <ErrBar text={err} onClose={() => setErr("")} />

        {result && (
          <div className="stack" style={{ gap: 6 }}>
            <div className="ok-callout" style={{ display: "block" }}>
              <b>已通过 IM 催促：</b>{result.sent.length > 0 ? result.sent.map((s) => s.name).join("、") : "（无人送达）"}
            </div>
            {result.skipped_cooldown.length > 0 && (
              <div className="callout" style={{ background: "var(--amber-soft, #fef3c7)", color: "var(--amber, #b45309)" }}>
                <Alert size={14} />
                <div>
                  <b>冷却中已跳过：</b>
                  {result.skipped_cooldown.map((s) => `${s.name}（${cooldownText(s.remaining_sec)}）`).join("；")}
                </div>
              </div>
            )}
            {result.failed.length > 0 && (
              <div className="callout" style={{ background: "var(--red-soft)", color: "var(--red)" }}>
                <Alert size={14} />
                <div>
                  <b>未送达 {result.failed.length} 人：</b>
                  {result.failed.map((f) => `${f.name}（${f.reason}）`).join("；")}
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}
