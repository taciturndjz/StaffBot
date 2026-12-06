import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { useSession } from "../session";
import { ChevronDown, ChevronRight, Plaza, Plus, Search, Star } from "../ui/icons";
import { Avatar } from "../ui/avatar";
import { Empty, ErrBar, Seg, Spinner, Status, useSortPref } from "../ui/kit";
import { SchedulesPanel } from "./SchedulesPage";

type Employee = components["schemas"]["Employee"];

export type AgentScope = "all" | "team" | "org" | "mine";
type SortKey = "favorited_at" | "updated_at" | "created_at" | "favorites";

const SORT_LABEL: Record<SortKey, string> = {
  favorited_at: "收藏时间",
  updated_at: "更新时间",
  created_at: "创建时间",
  favorites: "收藏热度",
};

const SCOPE_LABEL: Record<AgentScope, string> = {
  all: "全部", team: "本团队", org: "全企业", mine: "我创建的",
};

const GLYPHS = ["graphite", "indigo", "emerald", "amber", "rose", "sky"];

/** 用名称稳定映射到一个色盘，保证同一 Agent 每次颜色一致。 */
function glyphOf(e: Employee) {
  const s = e.id ?? e.name ?? "";
  let h = 0;
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) % 997;
  return GLYPHS[h % GLYPHS.length];
}

function summary(e: Employee) {
  const basic = (e.basic_config ?? {}) as { persona?: string; prompt?: string };
  const text = (basic.persona || basic.prompt || "").replace(/\s+/g, " ").trim();
  if (text) return text;
  switch (e.status) {
    case "draft": return "草稿 · 尚未提交上线审批";
    case "pending_approval": return "已提交上线审批，等待管理员处理";
    case "published": return "已上线 · 可在 IM 中直接对话";
    case "rejected": return "上线审批被驳回，请修改后重新提交";
    case "disabled": return "已停用";
    default: return "基础配置已编译为固定执行流程";
  }
}

function sourceBadge(e: Employee, me?: string) {
  if (e.owner_id && e.owner_id === me) return { text: "我创建的", accent: false };
  if (e.visibility_scope === "all") return { text: "全企业公开", accent: true };
  if ((e.visibility_scope as string) === "team") return { text: `${e.team_name || "团队"} · 团队共享`, accent: false };
  if (e.visibility_scope === "specific") return { text: "定向授权", accent: false };
  return { text: "仅创建者", accent: false };
}

function sortAgents(list: Employee[], key: SortKey, order: "desc" | "asc") {
  const dir = order === "asc" ? 1 : -1;
  return [...list].sort((a, b) => {
    const pick = (e: Employee) => {
      switch (key) {
        case "favorites": return e.favorite_count ?? 0;
        case "created_at": return e.created_at ?? "";
        case "favorited_at": return e.favorited_at ?? "";
        default: return e.updated_at ?? "";
      }
    };
    const x = pick(a);
    const y = pick(b);
    if (typeof x === "number" && typeof y === "number") return (x - y) * dir;
    return String(x).localeCompare(String(y)) * dir;
  });
}

export function AgentsPage({ mode, title, hint, onCreate, onOpen, tab, onTab }: {
  mode: "plaza" | "mine";
  title: string;
  hint?: string;
  onCreate: () => void;
  onOpen: (id: string) => void;
  /** 集市里的两个页签：Agent / 定时任务。 */
  tab?: "agents" | "schedules";
  onTab?: (t: "agents" | "schedules") => void;
}) {
  const { session } = useSession();
  const invalidate = useInvalidate();
  const [q, setQ] = useState("");
  const [scope, setScope] = useState<AgentScope>(mode === "mine" ? "mine" : "all");
  const [status, setStatus] = useState<"all" | "published" | "pending_approval" | "draft" | "rejected" | "disabled">("all");
  const [onlyFav, setOnlyFav] = useState(false);
  const [layout, setLayout] = useState<"grid" | "kanban">("grid");
  const [favOpen, setFavOpen] = useState(true);
  const [favSort, setFavSort] = useSortPref("sb.sort.fav", { key: "favorited_at" as SortKey, order: "desc" as "desc" | "asc" });
  const [mainSort, setMainSort] = useSortPref("sb.sort.main", { key: "updated_at" as SortKey, order: "desc" as "desc" | "asc" });
  const [busy, setBusy] = useState("");

  const view = mode === "plaza" ? (scope === "mine" ? "mine" : "available") : "mine";
  const agents = useQuery({
    queryKey: qk.agents(`${view}:${scope}`),
    queryFn: async () => unwrap(await api.GET("/agents", { params: { query: { view: view as "mine" | "available" | "all" } } })),
  });

  useEffect(() => { if (mode === "mine") setScope("mine"); }, [mode]);

  const filtered = useMemo(() => {
    const needle = q.trim().toLowerCase();
    return (agents.data ?? []).filter((e) => {
      if (mode === "mine" && e.owner_id !== session?.member.id) return false;
      if (scope === "org" && e.visibility_scope !== "all") return false;
      if (scope === "team" && (e.visibility_scope as string) !== "team" && (e.team_name ?? "") !== (session?.member.team_name ?? "")) return false;
      if (status !== "all" && e.status !== status) return false;
      if (onlyFav && !e.is_favorited) return false;
      if (!needle) return true;
      return `${e.display_name ?? ""} ${e.name ?? ""} ${summary(e)} ${e.owner_name ?? ""} ${e.team_name ?? ""}`.toLowerCase().includes(needle);
    });
  }, [agents.data, q, status, onlyFav, scope, mode, session?.member.id, session?.member.team_name]);

  const favs = useMemo(() => sortAgents(filtered.filter((e) => e.is_favorited), favSort.key, favSort.order), [filtered, favSort]);
  const rest = useMemo(() => sortAgents(filtered.filter((e) => !e.is_favorited), mainSort.key, mainSort.order), [filtered, mainSort]);

  const toggleFav = async (e: Employee, next: boolean) => {
    setBusy(e.id ?? "");
    await api.POST("/agents/{id}/favorite", { params: { path: { id: e.id ?? "" } }, body: { favorited: next } });
    setBusy("");
    invalidate();
  };

  const card = (e: Employee) => {
    const badge = sourceBadge(e, session?.member.id);
    return (
      <div className="agent-card clickable" key={e.id} role="button" tabIndex={0}
        aria-label={`打开 ${e.display_name}`}
        onClick={() => onOpen(e.id ?? "")}
        onKeyDown={(ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); onOpen(e.id ?? ""); } }}>
        <div className="top">
          <span className={`glyph av preset-${glyphOf(e)}`}>
            {e.display_name?.slice(0, 1).toUpperCase() ?? "·"}
          </span>
          <div className="who">
            <div className="nm">
              <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{e.display_name}</span>
              <span className={"field" + (badge.accent ? " accent" : "")}
                style={{ height: 22, fontSize: 11.5, padding: "0 7px" }}>{badge.text}</span>
            </div>
            <div className="hint" style={{ fontSize: 12.5, marginTop: 2 }}>{e.team_name || "未分组"}</div>
          </div>
          <button type="button" className={"star" + (e.is_favorited ? " on" : "")} disabled={busy === e.id}
            title={e.is_favorited ? "取消收藏" : "收藏到「我的收藏」"}
            onClick={(ev) => { ev.stopPropagation(); void toggleFav(e, !e.is_favorited); }}>
            <Star size={12} filled={e.is_favorited} />{e.favorite_count ?? 0}
          </button>
        </div>

        <div className="desc">{summary(e)}</div>

        <div className="chips">
          <Status value={e.status} />
          {e.channel_count ? <span className="field"><span className="k">渠道</span><span className="v">{e.channel_count}</span></span> : null}
          {e.mode === "advanced" ? <span className="tag">自定义编排</span> : <span className="tag">标准流程</span>}
        </div>

        <div className="foot">
          <Avatar name={e.owner_name} avatarURL={e.owner_avatar} size={22} />
          <span className="grow">{e.owner_name || "—"}</span>
          <button type="button" className="btn sm" onClick={(ev) => { ev.stopPropagation(); onOpen(e.id ?? ""); }}>
            {mode === "mine" ? "配置详情" : "对话/详情"}<ChevronRight size={12} />
          </button>
        </div>
      </div>
    );
  };

  const kanban = () => {
    const cols: { key: string; label: string; list: Employee[] }[] = [
      { key: "draft", label: "草稿", list: rest.filter((e) => e.status === "draft") },
      { key: "pending_approval", label: "待审批", list: rest.filter((e) => e.status === "pending_approval") },
      { key: "published", label: "已上线", list: rest.filter((e) => e.status === "published") },
      { key: "other", label: "已驳回 / 停用", list: rest.filter((e) => e.status === "rejected" || e.status === "disabled") },
    ];
    return (
      <div className="kanban">
        {cols.map((c) => (
          <div className="col" key={c.key}>
            <div className="col-head">{c.label}<span className="n">{c.list.length}</span></div>
            {c.list.length === 0 ? (
              <div className="hint" style={{ padding: "6px 2px" }}>暂无</div>
            ) : (
              c.list.map((e) => (
                <div className="kcard clickable" key={e.id} role="button" tabIndex={0}
                  onClick={() => onOpen(e.id ?? "")}
                  onKeyDown={(ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); onOpen(e.id ?? ""); } }}>
                  <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                    <span className="nm" style={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                      {e.display_name}
                    </span>
                    <Status value={e.status} />
                  </div>
                  <div className="hint" style={{ marginTop: 3 }}>{e.team_name || "未分组"} · v{e.favorite_count ?? 0} ★</div>
                </div>
              ))
            )}
          </div>
        ))}
      </div>
    );
  };

  return (
    <>
      <div className="page-head">
        <div>
          <div className="bar" style={{ gap: 10 }}>
            <div className="h1">{title}</div>
            {onTab && (
              <div className="seg sm">
                <button type="button" className={tab !== "schedules" ? "on" : ""} onClick={() => onTab("agents")}>Agent</button>
                <button type="button" className={tab === "schedules" ? "on" : ""} onClick={() => onTab("schedules")}>定时任务</button>
              </div>
            )}
          </div>
          {hint && <div className="hint" style={{ marginTop: 2 }}>{hint}</div>}
        </div>
        <div className="page-tools">
          <button type="button" className="btn primary" onClick={onCreate}><Plus size={14} />创建 Agent</button>
        </div>
      </div>

      {/* 搜索独占左侧、筛选靠右：比全部挤在标题右侧一行更好找、窄屏也不会挤成一条。 */}
      {tab !== "schedules" && <div className="toolbar">
        <div className="search">
          <Search size={14} />
          <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索 Agent / 创建人 / 分组" spellCheck={false} />
        </div>
        <div className="spacer" />
        <div className="tb-group">
          <Seg<AgentScope>
            small
            value={scope}
            onChange={setScope}
            options={(["all", "team", "org", "mine"] as AgentScope[]).map((v) => ({ value: v, label: SCOPE_LABEL[v] }))}
          />
          {mode === "mine" && (
            <Seg<typeof status>
              small
              value={status}
              onChange={setStatus}
              options={[
                { value: "all", label: "全部" },
                { value: "published", label: "已上线" },
                { value: "pending_approval", label: "待审批" },
                { value: "draft", label: "草稿" },
                { value: "rejected", label: "已驳回" },
              ]}
            />
          )}
          <button type="button" className={"star" + (onlyFav ? " on" : "")} onClick={() => setOnlyFav((v) => !v)} title="仅看收藏">
            <Star size={12} filled={onlyFav} />仅看收藏
          </button>
          {mode === "mine" && (
            <Seg<"grid" | "kanban">
              small
              value={layout}
              onChange={setLayout}
              options={[{ value: "grid", label: "卡片" }, { value: "kanban", label: "看板" }]}
            />
          )}
        </div>
      </div>}

      {tab === "schedules" && <SchedulesPanel />}

      {tab !== "schedules" && <ErrBar text={agents.error?.message ?? ""} onClose={() => void agents.refetch()} />}

      {tab !== "schedules" && (agents.isLoading && !agents.data ? (
        <div className="list"><div className="empty"><Spinner /></div></div>
      ) : (
        <div className="stack" style={{ gap: 12 }}>
          {favs.length > 0 && (
            <div className="card">
              <div className="card-h">
                <button type="button" className="btn sm ghost" style={{ gap: 4 }} onClick={() => setFavOpen((v) => !v)}>
                  {favOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                  <span className="fav-mark">★</span><b>我的收藏</b><span className="hint">· {favs.length}</span>
                </button>
                <span className="right">
                  <SortControls value={favSort} onChange={setFavSort} keys={["favorited_at", "updated_at", "created_at", "favorites"]} />
                </span>
              </div>
              {favOpen && <div className="fav-gallery">{favs.map(card)}</div>}
            </div>
          )}

          {!onlyFav && (
            <div className="card">
              <div className="card-h">
                <b>{favs.length > 0 ? "其余 Agent" : "全部 Agent"}</b>
                <span className="hint">· {rest.length}</span>
                <span className="right">
                  <SortControls value={mainSort} onChange={setMainSort} keys={["updated_at", "created_at", "favorites"]} />
                </span>
              </div>
              <div style={{ padding: 12 }}>
                {rest.length === 0 ? (
                  <Empty icon={<Plaza size={28} />}
                    title={q || status !== "all" ? "没有匹配的 Agent" : "还没有 Agent"}
                    hint={q || status !== "all" ? "换个关键词或筛选条件再试" : "创建一个 Agent，把它接到飞书、钉钉或通用 Webhook 上"}
                    action={<button type="button" className="btn primary" onClick={onCreate}><Plus size={14} />立即创建 Agent</button>} />
                ) : layout === "kanban" && mode === "mine" ? kanban() : (
                  <div className="agent-grid">{rest.map(card)}</div>
                )}
              </div>
            </div>
          )}
        </div>
      ))}
    </>
  );
}

function SortControls({ value, onChange, keys }: {
  value: { key: SortKey; order: "desc" | "asc" };
  onChange: (v: { key: SortKey; order: "desc" | "asc" }) => void;
  keys: SortKey[];
}) {
  const [open, setOpen] = useState(false);
  return (
    <span className="sort-bar">
      <span className="dropdown">
        <button type="button" className="field" onClick={() => setOpen((v) => !v)}>
          <span className="k">排序</span>
          <span className="v">{SORT_LABEL[value.key]}</span>
          <span className="chev"><ChevronDown size={11} /></span>
        </button>
        {open && (
          <>
            <div style={{ position: "fixed", inset: 0, zIndex: 30 }} onClick={() => setOpen(false)} />
            <div className="pop down" style={{ zIndex: 40 }}>
              {keys.map((k) => (
                <button key={k} type="button" onClick={() => { onChange({ ...value, key: k }); setOpen(false); }}>
                  {SORT_LABEL[k]}{value.key === k ? " ✓" : ""}
                </button>
              ))}
            </div>
          </>
        )}
      </span>
      <button type="button" className="btn sm"
        title={value.order === "desc" ? "当前：降序（点击切升序）" : "当前：升序（点击切降序）"}
        onClick={() => onChange({ ...value, order: value.order === "desc" ? "asc" : "desc" })}>
        {value.order === "desc" ? "↓ 降序" : "↑ 升序"}
      </button>
    </span>
  );
}
