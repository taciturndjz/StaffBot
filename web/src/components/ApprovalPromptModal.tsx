import { useState } from "react";
import { api, errText } from "../api/client";
import { useInvalidate } from "../api/queries";
import { Modal, ErrBar, Spinner } from "../ui/kit";

export type ApprovalKind = "employee_publish" | "channel_bind" | "access_share";

const TITLE: Record<ApprovalKind, string> = {
  employee_publish: "提交发布审批",
  channel_bind: "提交渠道绑定审批",
  access_share: "提交共享审批",
};

const HINT: Record<ApprovalKind, string> = {
  employee_publish: "当前账号未开通「直接发布上线」权限，提交后由您的直属管理员审批，通过即自动上线。",
  channel_bind: "当前账号未开通「直接绑定 IM 渠道」权限，提交后由直属管理员审批，通过即自动写入绑定。",
  access_share: "公开共享需要「配置公开与共享」权限，提交后由直属管理员审批，通过即自动生效。",
};

export function ApprovalPromptModal({ kind, agentID, channelIDs, visibilityScope, aclEntries, onClose, onDone }: {
  kind: ApprovalKind;
  agentID?: string;
  channelIDs?: string[];
  visibilityScope?: string;
  aclEntries?: { subject_type: string; subject_id: string; effect: string; permissions: string[] }[];
  onClose: () => void;
  onDone?: () => void;
}) {
  const invalidate = useInvalidate();
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [assignee, setAssignee] = useState("");

  const submit = async () => {
    setBusy(true);
    setErr("");
    let targetType = "employee";
    let targetID = agentID ?? "";
    const payload: Record<string, unknown> = { reason: reason.trim() || undefined };
    switch (kind) {
      case "channel_bind":
        payload.channel_ids = channelIDs ?? [];
        break;
      case "access_share":
        payload.visibility_scope = visibilityScope ?? "all";
        if (visibilityScope === "specific" && aclEntries?.length) {
          payload.acl = aclEntries;
        }
        break;
      default:
        break;
    }
    const res = await api.POST("/approvals", {
      body: { kind, target_type: targetType, target_id: targetID, payload },
    });
    setBusy(false);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    const a = res.data as { assignee_name?: string } | undefined;
    setAssignee(a?.assignee_name || "企业管理员");
    invalidate();
  };

  return (
    <Modal
      title={assignee ? "已提交审批" : TITLE[kind]}
      onClose={onClose}
      width={460}
      footer={
        assignee ? (
          <button type="button" className="btn primary" onClick={() => { onDone?.(); onClose(); }}>完成</button>
        ) : (
          <>
            <button type="button" className="btn outline" onClick={onClose}>取消</button>
            <button type="button" className="btn primary" disabled={busy} onClick={() => void submit()}>
              {busy ? <Spinner /> : null}提交申请
            </button>
          </>
        )
      }
    >
      {assignee ? (
        <div className="hint" style={{ lineHeight: 1.8 }}>
          申请已提交，审批人：<b>{assignee}</b>。<br />可在「我的申请」里查看处理进度；通过后功能自动生效。
        </div>
      ) : (
        <>
          <div className="hint" style={{ lineHeight: 1.7 }}>
            {HINT[kind]}
          </div>
          <div className="auth-field">
            <label>申请理由（可选）</label>
            <textarea className="inp" value={reason} onChange={(e) => setReason(e.target.value)}
              placeholder="例如：需要把巡检 Agent 发布到飞书群，供值班同事使用" />
          </div>
          <ErrBar text={err} onClose={() => setErr("")} />
        </>
      )}
    </Modal>
  );
}
