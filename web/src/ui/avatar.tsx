import { initials } from "./kit";

const PRESETS = ["graphite", "indigo", "emerald", "amber", "rose", "sky"];

export const AVATAR_PRESETS = PRESETS.map((p) => ({ value: `preset:${p}`, label: p, cls: `preset-${p}` }));

/** 上传图标的同源前缀：只认这一种相对路径（`//host` 这类协议相对写法一律当首字母回退，避免外链注入）。 */
const UPLOADED_PREFIX = "/api/console/v1/avatars/";

/** 是否是本系统上传的图标（可删除、可替换，与 http(s) 外链、preset 区分开）。 */
export function isUploadedAvatar(v?: string): boolean {
  return (v ?? "").startsWith(UPLOADED_PREFIX);
}

/** 图片头像：http(s) 外链或本系统上传的同源路径。 */
export function isImageAvatar(v?: string): boolean {
  const s = (v ?? "").trim();
  return isUploadedAvatar(s) || s.startsWith("http://") || s.startsWith("https://");
}

/** 头像：支持 preset:<name>、上传的同源路径、http(s) 图片与首字母回退。 */
export function Avatar({ name, avatarURL, size = 26 }: { name?: string; avatarURL?: string; size?: number }) {
  const v = (avatarURL ?? "").trim();
  const style = { width: size, height: size, fontSize: Math.max(10, Math.round(size * 0.4)) };
  if (v.startsWith("preset:")) {
    const cls = v.slice("preset:".length);
    return (
      <span className={`av preset-${PRESETS.includes(cls) ? cls : "graphite"}`} style={style} aria-label={name}>
        {initials(name)}
      </span>
    );
  }
  if (isImageAvatar(v)) {
    return (
      <span className="av fallback" style={style} aria-label={name}>
        <img src={v} alt={name ?? ""} referrerPolicy="no-referrer" />
      </span>
    );
  }
  return <span className="av fallback" style={style} aria-label={name}>{initials(name)}</span>;
}
