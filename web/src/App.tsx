import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "./api/client";
import { qk, unwrap } from "./api/queries";
import { AdminAgentsPage } from "./pages/AdminAgentsPage";
import { AdminAuditPage } from "./pages/AdminAuditPage";
import { AdminChannelsPage } from "./pages/AdminChannelsPage";
import { AdminMembersPage } from "./pages/AdminMembersPage";
import { AdminMCPPage } from "./pages/AdminMCPPage";
import { AdminModelsPage } from "./pages/AdminModelsPage";
import { AgentDetailPage } from "./pages/AgentDetailPage";
import { AgentsPage } from "./pages/AgentsPage";
import { ApprovalsPage } from "./pages/ApprovalsPage";
import { CreateAgentPage } from "./pages/CreateAgentPage";
import { LoginPage } from "./pages/LoginPage";
import { MyMemoriesPage } from "./pages/MyMemoriesPage";
import { MyModelsPage } from "./pages/MyModelsPage";
import { ProfileModal } from "./components/ProfileModal";
import { type Page, useRoute } from "./router";
import { roleLabel, useSession } from "./session";
import { Avatar } from "./ui/avatar";
import { AlertHost } from "./ui/alert";
import { Approve, ArrowLeft, ChevronDown, ChevronRight, Globe, Key, Ledger, Mark, Mine, Plaza, Plug, Plus, Users } from "./ui/icons";
import { ErrBar, Menu, Modal, Spinner } from "./ui/kit";

export function Root() {
  const { session, booting } = useSession();
  if (booting) return <div className="login"><Spinner /></div>;
  return session ? <App /> : <LoginPage />;
}

function backTo(from: "plaza" | "mine" | "governance"): Page {
  if (from === "plaza") return { kind: "plaza" };
  if (from === "governance") return { kind: "admin-agents" };
  return { kind: "mine" };
}

export function App() {
  const { session, leave, refresh } = useSession();
  const { page, go } = useRoute();
  const [menu, setMenu] = useState(false);
  const [pwOpen, setPwOpen] = useState(false);
  const [profileOpen, setProfileOpen] = useState(false);
  const [gwOpen, setGwOpen] = useState(false);
  const [toast, setToast] = useState<{ text: string; ok: boolean } | null>(null);

  const can = (key: string) => Boolean(session?.isEnterpriseAdmin || session?.keys.includes(key));
  const canApproval = can("approval.decide");
  const canGovern = can("workspace.employee_govern");
  const canMembers = can("member.manage");
  const canChannels = can("channel.manage");
  const canAudit = can("workspace.audit_view");
  // 模型路由（含企业共享路由）只归企业管理员；个人 BYOK 走「我的模型」。
  const canModels = Boolean(session?.isEnterpriseAdmin);
  // MCP 是外部系统接入：读全员可看，写在后端由 workspace.employee_govern 收口。
  const canMCP = Boolean(session?.isEnterpriseAdmin) || can("workspace.employee_govern");
  const isLeader = session?.primaryRole === "admin";

  const catalog = useQuery({ queryKey: qk.catalog, queryFn: async () => unwrap(await api.GET("/channels/catalog")) });
  const badges = useQuery({
    queryKey: qk.badges,
    enabled: canApproval,
    queryFn: async () => {
      const [ap, rt] = await Promise.all([
        api.GET("/approvals", { params: { query: { scope: "todo", status: "pending" } } }),
        api.GET("/runs/pending-approvals"),
      ]);
      const publish = unwrap(ap).length;
      const runtime = unwrap(rt).length;
      return { publish, runtime, total: publish + runtime };
    },
  });

  const denied =
    (page.kind === "approvals" && !canApproval) ||
    (page.kind === "admin-agents" && !(canGovern || isLeader)) ||
    (page.kind === "members" && !canMembers) ||
    (page.kind === "channels" && !canChannels) ||
    (page.kind === "models" && !canModels) ||
    (page.kind === "mcp" && !canMCP) ||
    (page.kind === "audit" && !canAudit);

  useEffect(() => {
    if (denied) go({ kind: "plaza" });
  }, [denied, go]);

  if (!session) return null;

  const active = navKey(page);
  const crumb = crumbOf(page);

  return (
    <div className="app">
      <aside className="side">
        <div className="side-top">
          <button type="button" className="brand" onClick={() => go({ kind: "plaza" })} title="返回 Agent 广场">
            <Mark size={18} className="mark" />
            <span>StaffBot</span>
          </button>
        </div>

        <div className="side-scroll">
          <div className="nav-gl">工作台</div>
          <NavButton icon={<Plaza size={16} />} label="Agent 集市" on={active === "plaza"} onClick={() => go({ kind: "plaza", tab: "agents" })} />
          <NavButton icon={<Mine size={16} />} label="我的 Agent" on={active === "mine"} onClick={() => go({ kind: "mine" })} />
          <NavButton icon={<Plus size={16} />} label="创建 Agent" on={active === "create"} onClick={() => go({ kind: "create" })} />
          <NavButton icon={<Key size={16} />} label="我的模型" on={active === "my-models"} onClick={() => go({ kind: "my-models" })} />
          <NavButton icon={<Approve size={16} />} label="我的申请" on={active === "my-approvals"} onClick={() => go({ kind: "my-approvals" })} />

          {(canApproval || canGovern || isLeader) && (
            <>
              <div className="nav-gl">审批与治理</div>
              {canApproval && (
                <NavButton icon={<Approve size={16} />} label="审批中心" on={active === "approvals"}
                  badge={badges.data?.total ? badges.data.total : undefined}
                  onClick={() => go({ kind: "approvals", tab: "publish" })} />
              )}
              {(canGovern || isLeader) && (
                <NavButton icon={<Globe size={16} />} label="Agent 治理" on={active === "admin-agents"}
                  onClick={() => go({ kind: "admin-agents" })} />
              )}
            </>
          )}

          {(canMembers || canChannels || canModels || canAudit || canMCP) && (
            <>
              <div className="nav-gl">系统管理</div>
              {canMembers && <NavButton icon={<Users size={16} />} label="成员与权限" on={active === "members"} onClick={() => go({ kind: "members" })} />}
              {canChannels && <NavButton icon={<Plug size={16} />} label="IM 渠道接入" on={active === "channels"} onClick={() => go({ kind: "channels" })} />}
              {canModels && <NavButton icon={<Globe size={16} />} label="模型与路由" on={active === "models"} onClick={() => go({ kind: "models" })} />}
              {canMCP && <NavButton icon={<Plug size={16} />} label="外部工具 MCP" on={active === "mcp"} onClick={() => go({ kind: "mcp" })} />}
              {canAudit && <NavButton icon={<Ledger size={16} />} label="审计日志" on={active === "audit"} onClick={() => go({ kind: "audit" })} />}
            </>
          )}
        </div>

        <div className="side-foot">
          <button type="button" className={"side-gw" + (catalog.error ? " off" : "")}
            onClick={() => (canChannels ? go({ kind: "channels" }) : setGwOpen(true))}
            title={canChannels ? "进入 IM 渠道接入" : "查看在线渠道状态"}>
            <i />
            <span>{catalog.error ? "网关不可用" : `网关在线 · ${catalog.data?.length ?? 0} 个渠道`}</span>
            <span className="arrow"><ChevronRight size={12} /></span>
          </button>
        </div>
      </aside>

      <div className="shell">
        <div className="topbar">
          <div className="crumb">
            {page.kind === "detail" && (
              <button type="button" className="back" onClick={() => go(backTo(page.from))} aria-label="返回">
                <ArrowLeft size={13} />返回
              </button>
            )}
            {crumb.map((c, i) => (
              <span key={c + i} style={{ display: "inline-flex", alignItems: "center", gap: 7 }}>
                {i > 0 && <i>/</i>}
                {i === crumb.length - 1 ? <b>{c}</b> : c}
              </span>
            ))}
          </div>
          <div className="top-actions">
            <div className="pop-wrap">
              <button type="button" className="user-chip" onClick={() => setMenu((m) => !m)} aria-expanded={menu}>
                <Avatar name={session.member.display_name} avatarURL={session.member.avatar_url} size={26} />
                <span className="nm">{session.member.display_name}</span>
                <span className={"role" + (session.isEnterpriseAdmin ? " ea" : "")}>{roleLabel(session.primaryRole)}</span>
                <span className="chev"><ChevronDown size={12} /></span>
              </button>
              {menu && (
                <>
                  <div style={{ position: "fixed", inset: 0, zIndex: 45 }} onClick={() => setMenu(false)} />
                  <Menu
                    className="down"
                    items={[
                      { label: "个人资料与头像", icon: <Users size={14} />, onClick: () => { setMenu(false); setProfileOpen(true); } },
                      { label: "我的记忆", icon: <Approve size={14} />, onClick: () => { setMenu(false); go({ kind: "my-memories" }); } },
                      { label: "修改密码", icon: <Key size={14} />, onClick: () => { setMenu(false); setPwOpen(true); } },
                      { label: "刷新权限", icon: <Approve size={14} />, onClick: async () => {
                        setMenu(false);
                        const r = await refresh();
                        setToast(r.ok ? { text: "权限已刷新", ok: true } : { text: r.text, ok: false });
                      } },
                      { label: "退出登录", danger: true, icon: <ArrowLeft size={14} />, onClick: leave },
                    ]}
                  />
                </>
              )}
            </div>
          </div>
        </div>

        <main className="main">
          {toast && <ErrBar text={toast.text} ok={toast.ok} onClose={() => setToast(null)} />}

          {page.kind === "plaza" && (
            <AgentsPage mode="plaza" title="Agent 集市"
              hint="Agent 广场与定时任务广场合并在这里：找 Agent、找别人公开的定时任务，复制到自己的 Agent 即用"
              tab={page.tab} onTab={(t) => go({ kind: "plaza", tab: t })}
              onCreate={() => go({ kind: "create" })} onOpen={(id) => go({ kind: "detail", id, from: "plaza" })} />
          )}
          {page.kind === "mine" && (
            <AgentsPage mode="mine" title="我的 Agent" hint="管理你创建的 Agent：草稿可直接试跑、可视化编排与提审上线"
              onCreate={() => go({ kind: "create" })} onOpen={(id) => go({ kind: "detail", id, from: "mine" })} />
          )}
          {page.kind === "admin-agents" && (canGovern || isLeader) && (
            <AdminAgentsPage
              canAll={Boolean(session.isEnterpriseAdmin)}
              onOpen={(id) => go({ kind: "detail", id, from: "governance" })}
            />
          )}
          {page.kind === "create" && (
            <CreateAgentPage onCancel={() => go({ kind: "plaza" })} onDone={(id) => go({ kind: "detail", id, from: "mine" })} />
          )}
          {page.kind === "detail" && (
            <AgentDetailPage key={page.id} id={page.id} from={page.from}
              onBack={() => go(backTo(page.from))}
              onOpenList={() => go({ kind: "mine" })}
              onChannels={canChannels ? () => go({ kind: "channels" }) : undefined} />
          )}
          {page.kind === "my-approvals" && (
            <ApprovalsPage mode="mine" tab="publish" onTab={() => {}} badgePublish={0} badgeRuntime={0} />
          )}
          {page.kind === "my-models" && <MyModelsPage />}
          {page.kind === "my-memories" && <MyMemoriesPage />}
          {page.kind === "approvals" && canApproval && (
            <ApprovalsPage mode="review" tab={page.tab} onTab={(tab) => go({ kind: "approvals", tab })}
              badgePublish={badges.data?.publish ?? 0} badgeRuntime={badges.data?.runtime ?? 0} />
          )}
          {page.kind === "members" && canMembers && <AdminMembersPage />}
          {page.kind === "channels" && canChannels && <AdminChannelsPage />}
          {page.kind === "models" && canModels && <AdminModelsPage />}
          {page.kind === "mcp" && canMCP && <AdminMCPPage />}
          {page.kind === "audit" && canAudit && <AdminAuditPage />}
        </main>
      </div>

      {pwOpen && <PasswordModal onClose={() => setPwOpen(false)} />}
      {profileOpen && <ProfileModal onClose={() => setProfileOpen(false)} />}
      {gwOpen && (
        <Modal title="在线 IM 渠道状态" onClose={() => setGwOpen(false)}
          footer={<button type="button" className="btn outline" onClick={() => void catalog.refetch()}>刷新</button>}>
          <div className="hint">你没有「IM 渠道接入管理」权限，此处只读展示当前在线渠道。</div>
          <div className="list" style={{ border: "1px solid var(--line-2)", borderRadius: 10 }}>
            {(catalog.data ?? []).length === 0 ? (
              <div className="empty"><b>暂无在线渠道</b><div>请联系企业管理员接入飞书 / 钉钉 / Webhook</div></div>
            ) : (
              (catalog.data ?? []).map((c) => (
                <div className="row" key={c.channel_id}>
                  <div className="tile-ic"><Plug size={13} /></div>
                  <div className="who">
                    <div className="name">{c.provider === "feishu" ? "飞书" : c.provider === "dingtalk" ? "钉钉" : "通用 Webhook"}</div>
                    <div className="sub mono">{c.provider_tenant_id ?? c.channel_id}</div>
                  </div>
                  <div className="fields"><span className="st ok"><i />在线</span></div>
                </div>
              ))
            )}
          </div>
          {catalog.error && <ErrBar text={errText(catalog.error)} />}
        </Modal>
      )}
    </div>
  );
}

function NavButton({ icon, label, on, onClick, badge }: {
  icon: React.ReactNode; label: string; on: boolean; onClick: () => void; badge?: number;
}) {
  return (
    <button type="button" className={"nav-b" + (on ? " on" : "")} aria-current={on ? "page" : undefined} onClick={onClick}>
      <span className="nav-ic">{icon}</span>
      <span>{label}</span>
      {badge ? <span className="badge">{badge}</span> : null}
    </button>
  );
}

function PasswordModal({ onClose }: { onClose: () => void }) {
  const [oldPw, setOldPw] = useState("");
  const [newPw, setNewPw] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [ok, setOk] = useState(false);

  const submit = async () => {
    setBusy(true);
    setErr("");
    const res = await api.POST("/me/password", { body: { old_password: oldPw, new_password: newPw } });
    setBusy(false);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setOk(true);
    window.setTimeout(onClose, 900);
  };

  return (
    <Modal title="修改密码" onClose={onClose}
      footer={
        <>
          <button type="button" className="btn outline" onClick={onClose}>取消</button>
          <button type="button" className="btn primary" disabled={busy || ok} onClick={() => void submit()}>
            {busy ? <Spinner /> : null}保存
          </button>
          <AlertHost />
    </>
      }
    >
      <div className="editor">
        <label>原密码</label>
        <input className="inp" type="password" value={oldPw} onChange={(e) => setOldPw(e.target.value)} autoComplete="current-password" autoFocus />
        <label>新密码</label>
        <input className="inp" type="password" value={newPw} onChange={(e) => setNewPw(e.target.value)} placeholder="至少 8 位" autoComplete="new-password" />
      </div>
      <ErrBar text={err} onClose={() => setErr("")} />
      {ok && <ErrBar text="密码已更新" ok />}
    </Modal>
  );
}

function navKey(page: Page): string {
  switch (page.kind) {
    case "detail":
      return page.from === "plaza" ? "plaza" : page.from === "governance" ? "admin-agents" : "mine";
    default:
      // 我的记忆只在用户菜单里进入，侧栏没有对应项 → 不高亮任何一项。
      return page.kind === "my-memories" ? "" : page.kind;
  }
}

function crumbOf(page: Page): string[] {
  switch (page.kind) {
    case "plaza": return ["工作台", "Agent 集市"];
    case "mine": return ["工作台", "我的 Agent"];
    case "create": return ["工作台", "创建 Agent"];

    case "my-models": return ["工作台", "我的模型"];
    case "detail":
      return page.from === "plaza" ? ["工作台", "Agent 广场", "Agent 详情"]
        : page.from === "governance" ? ["审批与治理", "Agent 治理", "Agent 详情"]
          : ["工作台", "我的 Agent", "Agent 详情"];
    case "my-approvals": return ["工作台", "我的申请"];
    case "my-memories": return ["工作台", "我的记忆"];
    case "approvals": return ["审批与治理", page.tab === "publish" ? "业务与权限审批" : page.tab === "runtime" ? "运行审批" : "我已处理"];
    case "admin-agents": return ["审批与治理", "Agent 治理"];
    case "members": return ["系统管理", "成员与权限"];
    case "channels": return ["系统管理", "IM 渠道接入"];
    case "models": return ["系统管理", "模型与路由"];
    case "mcp": return ["系统管理", "外部工具 MCP"];
    case "audit": return ["系统管理", "审计日志"];
  }
}
