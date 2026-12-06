import { useState } from "react";
import { api, errText } from "../api/client";
import { useInvalidate } from "../api/queries";
import { useSession } from "../session";
import { Avatar, AVATAR_PRESETS } from "../ui/avatar";
import { Modal, ErrBar, Req, Spinner } from "../ui/kit";

/** 个人资料：真实姓名/头像自助生效；团队名仅管理员可改（均不经审批）。 */
export function ProfileModal({ onClose }: { onClose: () => void }) {
  const { session, refresh } = useSession();
  const invalidate = useInvalidate();
  const m = session?.member;

  const [name, setName] = useState(m?.display_name ?? "");
  const [avatar, setAvatar] = useState(m?.avatar_url ?? "");
  const [team, setTeam] = useState(m?.team_name ?? "");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");

  const save = async () => {
    setBusy("save");
    setErr("");
    setMsg("");
    const res = await api.PUT("/me/profile", {
      body: { display_name: name.trim(), avatar_url: avatar, team_name: team.trim() },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg("资料已更新");
    invalidate();
    void refresh();
  };

  return (
    <Modal
      title="个人资料"
      onClose={onClose}
      width={520}
      footer={
        <>
          <button type="button" className="btn outline" onClick={onClose}>取消</button>
          <button type="button" className="btn primary" disabled={busy !== ""} onClick={() => void save()}>
            {busy === "save" ? <Spinner /> : null}保存资料
          </button>
        </>
      }
    >
      <div className="bar" style={{ gap: 12 }}>
        <Avatar name={name} avatarURL={avatar} size={44} />
        <div>
          <div style={{ fontSize: 13.5, fontWeight: 600 }}>{name || m?.display_name}</div>
          <div className="hint">{m?.email}</div>
        </div>
      </div>

      <div className="auth-field">
        <label>头像</label>
        <div className="tiles">
          <button type="button" className={"tile" + (avatar === "" ? " on" : "")} onClick={() => setAvatar("")}>
            <Avatar name={name} size={22} /><span className="nm">默认</span>
          </button>
          {AVATAR_PRESETS.map((p) => (
            <button key={p.value} type="button" className={"tile" + (avatar === p.value ? " on" : "")}
              onClick={() => setAvatar(p.value)}>
              <Avatar name={name} avatarURL={p.value} size={22} /><span className="nm">{p.label}</span>
            </button>
          ))}
        </div>
        <input className="inp" value={avatar.startsWith("http") ? avatar : ""} placeholder="或粘贴 https:// 图片地址"
          onChange={(e) => setAvatar(e.target.value.trim())} spellCheck={false} />
      </div>

      <div className="editor">
        <label>真实姓名 <Req /></label>
        <input className="inp" value={name} onChange={(e) => setName(e.target.value)} maxLength={30} />
        <label>所属团队</label>
        {session?.isAdmin ? (
          <input className="inp" value={team} onChange={(e) => setTeam(e.target.value)} placeholder="例如：研发一组" maxLength={40} />
        ) : (
          <span className="hint">{team || "未设置"}</span>
        )}
      </div>
      <div className="hint">真实姓名用于审计留痕；改名会记录旧名与新名（无需审批）。团队归属由管理员调整。</div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok={msg.includes("已")} onClose={() => setMsg("")} />
    </Modal>
  );
}
