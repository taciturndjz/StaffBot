import { useRef, useState } from "react";
import { api } from "../api/client";
import { AVATAR_PRESETS, Avatar, isUploadedAvatar } from "../ui/avatar";
import { Plus } from "../ui/icons";
import { Spinner } from "../ui/kit";

/** 与后端 MaxAvatarBytes 对齐：先在前端挡一次，省一次往返；权威校验始终在服务端。 */
const MAX_AVATAR_BYTES = 200 * 1024;

/** POST /avatars（multipart）→ 同源 url。图片落对象存储，DB 里只留这个字符串。 */
async function uploadAvatar(file: File): Promise<string> {
  const form = new FormData();
  form.append("file", file);
  // 生成物把 binary 字段裁成 string，运行时必须是 File；只在这一处显式转换（鉴权头由 api 中间件加）。
  const { data, error } = await api.POST("/avatars", {
    body: { file } as unknown as { file: string },
    bodySerializer: () => form,
  });
  if (error || !data?.url) throw new Error(error?.message ?? "上传失败");
  return data.url;
}

/**
 * 图标选择器：预设色板 + 上传图片。
 * 值域仍是 `spec.identity.avatar` 那一个字符串（`preset:xxx` 或图片地址），不引入第二套字段。
 */
export function AvatarPicker({ value, name, disabled, onChange }: {
  value?: string;
  name?: string;
  disabled?: boolean;
  onChange: (v: string) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const input = useRef<HTMLInputElement>(null);
  const uploaded = isUploadedAvatar(value);

  const pick = async (file?: File | null) => {
    if (!file) return;
    setErr("");
    if (!/^image\/(png|jpeg)$/.test(file.type)) {
      setErr("只支持 PNG / JPEG");
      return;
    }
    if (file.size > MAX_AVATAR_BYTES) {
      setErr("图片不能超过 200KB，请先压缩");
      return;
    }
    setBusy(true);
    try {
      onChange(await uploadAvatar(file));
    } catch (e) {
      setErr(e instanceof Error ? e.message : "上传失败");
    } finally {
      setBusy(false);
      if (input.current) input.current.value = "";
    }
  };

  return (
    <div className="stack" style={{ gap: 5 }}>
      <div className="pill-row">
        {AVATAR_PRESETS.map((p) => (
          <button key={p.value} type="button" disabled={disabled}
            className={"av-pick" + (value === p.value ? " on" : "")}
            onClick={() => onChange(p.value)} title={p.label}>
            <Avatar name={name || "A"} avatarURL={p.value} size={26} />
          </button>
        ))}
        <label className={"av-pick" + (uploaded ? " on" : "")} title="上传图片（PNG/JPEG，≤200KB）"
          style={{ cursor: disabled ? "not-allowed" : "pointer" }}>
          {uploaded ? <Avatar name={name} avatarURL={value} size={26} />
            : busy ? <Spinner /> : <Plus size={14} />}
          <input ref={input} type="file" accept="image/png,image/jpeg" className="file-hidden"
            disabled={disabled || busy} onChange={(e) => void pick(e.target.files?.[0])} />
        </label>
        {uploaded && (
          <button type="button" className="tag" disabled={disabled}
            onClick={() => onChange("preset:graphite")}>恢复预设</button>
        )}
      </div>
      {err && <div className="hint" style={{ color: "var(--red)" }}>{err}</div>}
    </div>
  );
}
