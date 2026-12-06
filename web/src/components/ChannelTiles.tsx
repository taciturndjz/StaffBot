import { useMemo, useState } from "react";
import type { components } from "../api/schema";
import { Check, Plug, Search } from "../ui/icons";
import { PROVIDER_LABEL } from "../ui/kit";

type Channel = components["schemas"]["Channel"];

/** 渠道无框磁贴墙：带搜索与滚动，选中的排在最前并亮起细勾。 */
export function ChannelTiles({ channels, picked, onChange }: {
  channels: Channel[];
  picked: string[];
  onChange: (next: string[]) => void;
}) {
  const [q, setQ] = useState("");

  const rows = useMemo(() => {
    const needle = q.trim().toLowerCase();
    const list = channels
      .map((c) => {
        const id = c.channel_id ?? "";
        const label = `${PROVIDER_LABEL[c.provider ?? ""] ?? c.provider} · ${c.provider_tenant_id ?? id.slice(0, 8)}`;
        return { id, label, on: picked.includes(id) };
      })
      .filter((r) => (needle ? r.label.toLowerCase().includes(needle) : true));
    return [...list.filter((r) => r.on), ...list.filter((r) => !r.on)];
  }, [channels, picked, q]);

  if (channels.length === 0) {
    return <div className="hint">还没有可用渠道，请管理员先在「系统管理 · IM 渠道接入」中添加。</div>;
  }

  return (
    <div className="stack" style={{ gap: 8 }}>
      <div className="search sm">
        <Search size={12} />
        <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索渠道" spellCheck={false} />
      </div>
      <div className="tiles scroll">
        {rows.map((r) => (
          <button key={r.id} type="button" className={"tile" + (r.on ? " on" : "")}
            onClick={() => onChange(r.on ? picked.filter((x) => x !== r.id) : [...picked, r.id])}>
            <span className="tile-ic"><Plug size={13} /></span>
            <span className="nm">{r.label}</span>
            {r.on ? <span className="tick"><Check size={13} /></span> : <span className="have" style={{ background: "var(--faint)" }} />}
          </button>
        ))}
        {rows.length === 0 && <div className="hint" style={{ padding: "8px 2px" }}>没有匹配的渠道</div>}
      </div>
      <div className="hint">已选择 {picked.length} 个渠道</div>
    </div>
  );
}
