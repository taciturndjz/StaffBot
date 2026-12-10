import { useEffect, useRef, useState } from "react";
import type { ReactNode, RefObject } from "react";
import { Alert, Check, ChevronDown, Copy, Plus, Search, X } from "./icons";

/* ---------- 加载占位 ---------- */

/**
 * 骨架占位：首次加载用，替代「空态里放 Spinner」。
 * row = 列表行（图标 + 两行文字 + 右侧胶囊），card = 卡片网格。
 * bare = 只出骨架行、不带 .list 外壳（页面自己已经有一个 .list 容器时用）。
 */
export function Skeleton({ rows = 4, kind = "row", bare = false }: { rows?: number; kind?: "row" | "card"; bare?: boolean }) {
  const items = Array.from({ length: rows }, (_, i) => i);
  if (kind === "card") {
    return (
      <div className="agent-grid" aria-hidden="true">
        {items.map((i) => <div className="sk" key={i} style={{ height: 152, borderRadius: "var(--r-xl)" }} />)}
      </div>
    );
  }
  const lines = items.map((i) => (
    <div className="row" key={i}>
      <span className="sk sk-circle" style={{ width: 26, height: 26 }} />
      <div className="who sk-stack">
        <span className="sk sk-line" style={{ width: `${46 + ((i * 13) % 28)}%` }} />
        <span className="sk sk-line" style={{ width: `${24 + ((i * 7) % 18)}%`, height: 8 }} />
      </div>
      <span className="sk" style={{ width: 68, height: 22, borderRadius: "var(--r-xs)" }} />
    </div>
  ));
  return bare ? <>{lines}</> : <div className="list" aria-hidden="true">{lines}</div>;
}

/* ---------- toast ---------- */

type ToastItem = { id: number; text: string; tone: "ok" | "err" };
let toastSeq = 0;
let pushToast: ((t: ToastItem) => void) | null = null;

/**
 * 动作结果反馈：右下角浮层，3.6s 自动消失，与页面滚动位置无关。
 * 调用方不需要挂载任何组件——宿主 <ToastHost/> 在 App 根部挂一次即可。
 */
export function toast(text: string, tone: "ok" | "err" = "ok") {
  pushToast?.({ id: ++toastSeq, text, tone });
}

export function ToastHost() {
  const [items, setItems] = useState<ToastItem[]>([]);

  useEffect(() => {
    pushToast = (t) => {
      setItems((prev) => [...prev.slice(-3), t]);
      window.setTimeout(() => setItems((prev) => prev.filter((x) => x.id !== t.id)), 3600);
    };
    return () => { pushToast = null; };
  }, []);

  if (items.length === 0) return null;
  return (
    <div className="toast-host" role="status" aria-live="polite">
      {items.map((t) => (
        <div className={"toast " + t.tone} key={t.id}>
          <span className="toast-ic">{t.tone === "ok" ? <Check size={14} /> : <Alert size={14} />}</span>
          <span>{t.text}</span>
          <button type="button" className="toast-x" aria-label="关闭"
            onClick={() => setItems((prev) => prev.filter((x) => x.id !== t.id))}><X size={12} /></button>
        </div>
      ))}
    </div>
  );
}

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
  const box = useRef<HTMLDivElement>(null);
  const close = useRef(onClose);
  close.current = onClose;

  useOverlay(box, close);

  return (
    <div className="modal" role="dialog" aria-modal="true" aria-label={title}
      onMouseDown={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div className="dialog" ref={box} tabIndex={-1} style={width ? { width: `min(${width}px, 100%)` } : undefined}>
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

/**
 * 浮层通用行为：Esc 关闭、锁页面滚动、打开时把焦点移进来、关闭后还原焦点、Tab 不逃出浮层。
 * onClose 走 ref，避免调用方每次渲染换新函数导致监听反复重绑。
 */
function useOverlay(box: RefObject<HTMLDivElement | null>, close: RefObject<() => void>) {
  useEffect(() => {
    const el = box.current;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") { close.current(); return; }
      if (e.key !== "Tab" || !el) return;
      const f = Array.from(el.querySelectorAll<HTMLElement>(
        'button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
      ));
      if (f.length === 0) return;
      const first = f[0];
      const last = f[f.length - 1];
      if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
      else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
    };
    window.addEventListener("keydown", onKey);

    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const prevFocus = document.activeElement as HTMLElement | null;
    // 浮层内已有 autoFocus 的控件时不要抢焦点。
    if (el && !el.contains(document.activeElement)) el.focus();

    return () => {
      window.removeEventListener("keydown", onKey);
      document.body.style.overflow = prevOverflow;
      prevFocus?.focus?.();
    };
  }, [box, close]);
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
  const box = useRef<HTMLDivElement>(null);
  const close = useRef(onClose);
  close.current = onClose;

  useOverlay(box, close);

  return (
    <div className="sheet-mask" role="dialog" aria-modal="true"
      // 抽屉必须有个可读名字：屏幕阅读器与自动化都以 aria-label 定位（否则只能靠位置猜）。
      aria-label={typeof title === "string" ? title : "详情面板"}
      onMouseDown={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <aside className="sheet" ref={box} tabIndex={-1} style={{ width: `min(${width}px, 100vw)` }}>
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
