import { useEffect, useState } from "react";
import type { ReactNode } from "react";
import { Check, ChevronDown, Copy, Plus, Search, X } from "./icons";

/* ---------- controls ---------- */

export function Seg<T extends string>({ value, options, onChange, small }: {
  value: T;
  options: { value: T; label: ReactNode }[];
  onChange: (v: T) => void;
  small?: boolean;
}) {
  return (
    <div className={"seg" + (small ? " sm" : "")} role="tablist">
      {options.map((o) => (
        <button key={o.value} type="button" role="tab" aria-selected={o.value === value}
          className={o.value === value ? "on" : ""} onClick={() => onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  );
}

/** 必填标记：统一用主题色，避免 `*` 被当成普通灰字忽略（a11y 上交给 aria-required）。 */
export function Req() {
  return <span className="req" aria-hidden="true">*</span>;
}

export function Switch({ on, onToggle, label, disabled }: { on: boolean; onToggle: () => void; label?: string; disabled?: boolean }) {
  return <button type="button" role="switch" aria-checked={on} aria-label={label} disabled={disabled}
    className={"switch" + (on ? " on" : "")} onClick={onToggle} />;
}

export function ErrBar({ text, ok, onClose }: { text: string; ok?: boolean; onClose?: () => void }) {
  if (!text) return null;
  return (
    <div className={"errbar" + (ok ? " ok" : "")} role="status">
      <span>{text}</span>
      {onClose && <button type="button" className="x" onClick={onClose} aria-label="关闭"><X size={12} /></button>}
    </div>
  );
}

export function Empty({ icon, title, hint, action }: { icon: ReactNode; title: string; hint?: string; action?: ReactNode }) {
  return (
    <div className="empty">
      <div className="ec">{icon}</div>
      <b>{title}</b>
      {hint && <div>{hint}</div>}
      {action}
    </div>
  );
}

export function Spinner() {
  return <span className="spin" aria-label="加载中" />;
}

export function Modal({ title, children, footer, onClose, width }: {
  title: string;
  children: ReactNode;
  footer?: ReactNode;
  onClose: () => void;
  width?: number;
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") onClose(); };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  return (
    <div className="modal" role="dialog" aria-modal="true" aria-label={title}
      onMouseDown={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div className="dialog" style={width ? { width: `min(${width}px, 100%)` } : undefined}>
        <div className="dlg-head">
          <span>{title}</span>
          <button type="button" className="more" style={{ marginLeft: "auto" }} onClick={onClose} aria-label="关闭"><X size={13} /></button>
        </div>
        <div className="dlg-body">{children}</div>
        {footer && <div className="dlg-foot">{footer}</div>}
      </div>
    </div>
  );
}

export function ConfirmModal({ title, body, warning, confirmText = "确认", danger, busy, onCancel, onConfirm }: {
  title: string;
  body: React.ReactNode;
  /** 红色警示块：写明不可逆后果（danger 时强烈建议传）。 */
  warning?: ReactNode;
  confirmText?: string;
  danger?: boolean;
  busy?: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  return (
    <Modal
      title={title}
      onClose={onCancel}
      footer={
        <>
          <button type="button" className="btn outline" onClick={onCancel}>取消</button>
          <button type="button" className={danger ? "btn danger-solid" : "btn primary"}
            disabled={busy} onClick={onConfirm}>
            {busy ? <Spinner /> : null}{confirmText}
          </button>
        </>
      }
    >
      <div className="hint" style={{ lineHeight: 1.7 }}>{body}</div>
      {warning && (
        <div className="danger-callout">
          <span aria-hidden="true">⚠</span>
          <div>{warning}</div>
        </div>
      )}
    </Modal>
  );
}

/** 右侧滑出抽屉：成员一站式编辑、审批详情等宽内容场景。 */
export function SlideDrawer({ title, subtitle, width = 560, onClose, footer, children }: {
  title: ReactNode;
  subtitle?: ReactNode;
  width?: number;
  onClose: () => void;
  footer?: ReactNode;
  children: ReactNode;
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") onClose(); };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  return (
    <div className="sheet-mask" role="dialog" aria-modal="true"
      // 抽屉必须有个可读名字：屏幕阅读器与自动化都以 aria-label 定位（否则只能靠位置猜）。
      aria-label={typeof title === "string" ? title : "详情面板"}
      onMouseDown={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <aside className="sheet" style={{ width: `min(${width}px, 100vw)` }}>
        <div className="sheet-head">
          <div style={{ minWidth: 0, flex: 1 }}>
            <div className="sheet-title">{title}</div>
            {subtitle && <div className="hint" style={{ marginTop: 2 }}>{subtitle}</div>}
          </div>
          <button type="button" className="btn sm icon-only" onClick={onClose} aria-label="关闭"><X size={13} /></button>
        </div>
        <div className="sheet-body">{children}</div>
        {footer && <div className="sheet-foot">{footer}</div>}
      </aside>
    </div>
  );
}

export type ComboOption = { value: string; label: string; sub?: string; count?: number };

/** 搜索 + 下拉二合一；canCreate 时允许「新建并选中」。countSuffix 默认「人」（成员选择器）。 */
export function Combobox({ value, options, canCreate, placeholder, emptyText, onCreate, onChange, countSuffix = "人" }: {
  value: string;
  options: ComboOption[];
  canCreate?: boolean;
  placeholder?: string;
  emptyText?: string;
  onCreate?: (label: string) => void;
  onChange: (value: string) => void;
  countSuffix?: string;
}) {
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const needle = q.trim().toLowerCase();
  const matched = options.filter((o) => !needle
    || o.label.toLowerCase().includes(needle)
    || (o.sub ?? "").toLowerCase().includes(needle));
  const exact = options.some((o) => o.label.toLowerCase() === needle);
  const current = options.find((o) => o.value === value);

  return (
    <div className="combo">
      <div className="combo-box">
        <Search size={13} />
        <input
          value={open ? q : (current?.label ?? "")}
          onFocus={() => { setQ(""); setOpen(true); }}
          onChange={(e) => { setQ(e.target.value); setOpen(true); }}
          placeholder={current?.label || placeholder || "搜索或下拉选择…"}
          spellCheck={false}
        />
        {value && !open && (
          <button type="button" className="combo-clear" aria-label="清除"
            onClick={() => onChange("")}>×</button>
        )}
        <ChevronDown size={13} />
      </div>
      {open && (
        <>
          <div className="combo-backdrop" onClick={() => setOpen(false)} />
          <div className="combo-pop">
            {matched.length === 0 && !canCreate && (
              <div className="combo-empty">{emptyText ?? "无匹配项"}</div>
            )}
            {matched.map((o) => (
              <button key={o.value} type="button" className={"combo-opt" + (o.value === value ? " on" : "")}
                onClick={() => { onChange(o.value); setOpen(false); setQ(""); }}>
                <span className="nm">
                  {o.label}
                  {o.sub && <span className="sub">{o.sub}</span>}
                </span>
                {typeof o.count === "number" && <span className="cnt">{o.count} {countSuffix}</span>}
                {o.value === value && <Check size={13} />}
              </button>
            ))}
            {canCreate && q.trim().length >= 2 && !exact && (
              <button type="button" className="combo-opt create"
                onClick={() => { onCreate?.(q.trim()); setOpen(false); setQ(""); }}>
                <Plus size={13} />
                <span className="nm">新建「<b>{q.trim()}</b>」并选中</span>
              </button>
            )}
          </div>
        </>
      )}
    </div>
  );
}

export function Menu({ items, className }: { items: { label: string; icon?: ReactNode; danger?: boolean; onClick: () => void }[]; className?: string }) {
  return (
    <div className={"pop " + (className ?? "up")}>
      {items.map((it) => (
        <button key={it.label} type="button" className={it.danger ? "danger" : ""} onClick={it.onClick}>
          {it.icon}{it.label}
        </button>
      ))}
    </div>
  );
}

export function CopyText({ text, label }: { text: string; label?: string }) {
  const [done, setDone] = useState(false);
  return (
    <button type="button" className="field" title={text}
      onClick={() => {
        void navigator.clipboard.writeText(text).then(() => {
          setDone(true);
          window.setTimeout(() => setDone(false), 1200);
        }).catch(() => setDone(false));
      }}>
      <span className="mono" style={{ overflow: "hidden", textOverflow: "ellipsis", maxWidth: 220 }}>{label ?? text}</span>
      {done ? <Check size={12} /> : <Copy size={12} />}
    </button>
  );
}

/* ---------- formatting ---------- */

export function fmtTime(iso?: string) {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const now = Date.now();
  const diff = (now - d.getTime()) / 1000;
  if (diff >= 0 && diff < 60) return "刚刚";
  if (diff >= 0 && diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
  if (diff >= 0 && diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

export function initials(name?: string) {
  const s = (name ?? "").trim();
  if (!s) return "·";
  return /^[\x00-\x7f]+$/.test(s) ? s.slice(0, 1).toUpperCase() : s.slice(0, 1);
}

export const PROVIDER_LABEL: Record<string, string> = {
  feishu: "飞书",
  dingtalk: "钉钉",
  webhook: "通用 Webhook",
  web: "Web",
};

export const STATUS_META: Record<string, { label: string; tone: string; dot: "ok" | "wait" | "bad" | "" }> = {
  draft: { label: "草稿", tone: "", dot: "" },
  pending_approval: { label: "待审批", tone: "wait", dot: "wait" },
  published: { label: "已上线", tone: "ok", dot: "ok" },
  rejected: { label: "已驳回", tone: "bad", dot: "bad" },
  disabled: { label: "已停用", tone: "bad", dot: "bad" },
  active: { label: "正常", tone: "ok", dot: "ok" },
  approved: { label: "已通过", tone: "ok", dot: "ok" },
  pending: { label: "待处理", tone: "wait", dot: "wait" },
  succeeded: { label: "执行成功", tone: "ok", dot: "ok" },
  failed: { label: "执行失败", tone: "bad", dot: "bad" },
  paused: { label: "等待人工确认", tone: "wait", dot: "wait" },
  running: { label: "执行中", tone: "", dot: "ok" },
  queued: { label: "排队中", tone: "", dot: "" },
  cancelled: { label: "已取消", tone: "", dot: "" },
};

export function Status({ value, text }: { value?: string; text?: string }) {
  const m = STATUS_META[value ?? ""] ?? { label: value ?? "—", tone: "", dot: "" };
  return <span className={"st " + m.tone}><i />{text ?? m.label}</span>;
}

/** 排序偏好持久化（收藏区与主区各自独立）。 */
export function useSortPref<T extends { key: string; order: "desc" | "asc" }>(storageKey: string, initial: T) {
  const [value, setValue] = useState<T>(() => {
    try {
      const raw = localStorage.getItem(storageKey);
      if (!raw) return initial;
      const parsed = JSON.parse(raw) as T;
      return parsed?.key && parsed?.order ? parsed : initial;
    } catch {
      return initial;
    }
  });
  const set = (next: T) => {
    setValue(next);
    try {
      localStorage.setItem(storageKey, JSON.stringify(next));
    } catch {
      // 隐私模式下忽略
    }
  };
  return [value, set] as const;
}
