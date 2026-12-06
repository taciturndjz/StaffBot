import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { unwrap } from "../api/queries";
import type { CapabilityChip } from "../lib/spec";
import { Bolt, Check, Doc, Ledger, Plug, Shield } from "../ui/icons";
import { Spinner } from "../ui/kit";

const ICONS: Record<string, React.ReactNode> = {
  doc: <Doc size={14} />,
  memory: <Ledger size={14} />,
  shield: <Shield size={14} />,
  plan: <Bolt size={14} />,
  box: <Plug size={14} />,
};

function cleanCopy(s?: string): string {
  if (!s) return "";
  return s
    .replace(/（todo_write）|\(todo_write\)/g, "")
    .replace(/做\s*ACL\s*过滤/g, "按阅读权限过滤")
    .replace(/只读\s*rootfs/g, "默认只读隔离")
    .replace(/Stage\s*2\s*开放（capability-hub\s*\+\s*Docker\s*沙箱）/g, "下一阶段开放（安全容器沙箱）");
}

/**
 * 能力胶囊：目录来自后端（`GET /agents/capability-catalog`），前端只负责渲染与勾选。
 * 悬停/键盘 Focus 150ms 后弹出详解；available=false 的项灰显且不可选（不做假开关）。
 */
export function CapabilityChips({
  value,
  onChange,
  disabled,
}: {
  value: string[];
  onChange: (ids: string[]) => void;
  disabled?: boolean;
}) {
  const q = useQuery({
    queryKey: ["agents", "capabilities"],
    queryFn: async () => (await unwrap(await api.GET("/agents/capability-catalog"))).capabilities ?? [],
  });
  const chips: CapabilityChip[] = useMemo(() => q.data ?? [], [q.data]);
  const [openId, setOpenId] = useState("");
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => () => window.clearTimeout(timer.current), []);

  // 150ms 防抖：鼠标扫过一排胶囊时不会疯狂闪面板。
  const show = (id: string) => {
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setOpenId(id), 150);
  };
  const hide = () => {
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setOpenId(""), 80);
  };

  if (q.isLoading) return <div className="hint"><Spinner /> 正在读取能力目录…</div>;
  if (q.error) return <div className="hint">能力目录读取失败：{errText(q.error)}</div>;

  return (
    <div className="cap-grid">
      {chips.map((c) => {
        const on = value.includes(c.id);
        const usable = c.available !== false;
        const open = openId === c.id;
        return (
          <div key={c.id} className="cap-wrap" onMouseEnter={() => show(c.id)} onMouseLeave={hide}>
            <button
              type="button"
              className={"cap-chip" + (on ? " on" : "") + (usable ? "" : " off")}
              aria-pressed={on}
              aria-describedby={open ? `cap-pop-${c.id}` : undefined}
              disabled={disabled || !usable}
              onFocus={() => show(c.id)}
              onBlur={hide}
              onClick={() => onChange(on ? value.filter((x) => x !== c.id) : [...value, c.id])}
            >
              <span className="cap-ic" aria-hidden>{ICONS[c.icon ?? ""] ?? <Plug size={14} />}</span>
              <span className="cap-txt">
                <b>{c.title}</b>
                <small>{cleanCopy(c.summary)}</small>
              </span>
              {on ? <span className="cap-on"><Check size={12} /></span> : null}
              {usable ? null : <span className="cap-soon">即将开放</span>}
            </button>
            {open && (
              <div className="cap-pop" id={`cap-pop-${c.id}`} role="tooltip">
                <b>{c.title}</b>
                <p>{cleanCopy(c.summary)}</p>
                {(c.use_cases ?? []).length > 0 && (
                  <div className="cap-block">
                    <span>适用场景</span>
                    <ul>{(c.use_cases ?? []).map((u) => <li key={u}>{u}</li>)}</ul>
                  </div>
                )}
                <div className="cap-block">
                  <span>权限与安全</span>
                  <p>{cleanCopy(c.permission_note)}</p>
                </div>
                {!usable && c.unavailable_hint ? <p className="cap-warn">{cleanCopy(c.unavailable_hint)}</p> : null}
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
