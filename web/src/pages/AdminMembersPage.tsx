import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { useSession } from "../session";
import { Avatar } from "../ui/avatar";
import { Plus, Trash, Users } from "../ui/icons";
import { Combobox, ConfirmModal, ErrBar, Modal, Spinner, Status } from "../ui/kit";

type Member = components["schemas"]["Member"];
type Team = components["schemas"]["Team"];

const ROLE_LABEL: Record<string, string> = {
  enterprise_admin: "企业管理员",
  admin: "团队管理员",
  member: "普通员工",
};

export function AdminMembersPage() {
  const { session } = useSession();
  const invalidate = useInvalidate();
  const isEA = Boolean(session?.isEnterpriseAdmin);
  const [edit, setEdit] = useState<Member | null>(null);
  const [creating, setCreating] = useState(false);
  const [teamsOpen, setTeamsOpen] = useState(false);
  const [err, setErr] = useState("");

  // 成员列表按 id 游标分页：下一页游标由服务端放在 X-Next-Cursor 头里。
  // 一次拉全量在成员过千时会让首屏变慢，也让「共 N 人」变成一句谎话。
  const members = useQuery({ queryKey: qk.members, queryFn: () => fetchMembersPage() });
  const [more, setMore] = useState<Member[]>([]);
  // null = 还没翻过页（用首屏响应头）；"" = 已翻到最后一页（哪怕首屏头里还有值）。
  // 用 null/"" 区分「未知」与「没有更多」，否则按钮会永远挂着。
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const loadMore = async () => {
    const cursor = nextCursor ?? members.data?.next ?? "";
    if (!cursor) return;
    setLoadingMore(true);
    try {
      const page = await fetchMembersPage(cursor);
      setMore((prev) => [...prev, ...page.items]);
      setNextCursor(page.next);
    } catch (e) {
      setErr(errText(e));
    } finally {
      setLoadingMore(false);
    }
  };
  const teams = useQuery({ queryKey: qk.teams, queryFn: async () => unwrap(await api.GET("/admin/teams")) });
  const list: Member[] = [...(members.data?.items ?? []), ...more];
  const teamList: Team[] = teams.data ?? [];

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">成员与团队</div>
          <div className="hint" style={{ marginTop: 2 }}>
            三级固定角色：普通员工 / 团队管理员 / 企业管理员。团队是扁平一层，审批路由到团队负责人。
          </div>
        </div>
        <div className="page-tools">
          <button type="button" className="btn outline" onClick={() => setTeamsOpen(true)}>
            <Users size={14} />管理团队
          </button>
          <button type="button" className="btn primary" onClick={() => setCreating(true)}>
            <Plus size={14} />新建成员
          </button>
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />

      <div className="card">
        <div className="card-h">
          <b>成员</b>
          <span className="hint">共 {list.length} 人</span>
        </div>
        <div className="card-b" style={{ gap: 6 }}>
          {members.isLoading ? <Spinner /> : null}
          {list.map((m) => (
            <div className="perm-item" key={m.id}>
              <Avatar name={m.display_name} avatarURL={m.avatar_url} size={30} />
              <div className="meta">
                <div className="lbl">
                  {m.display_name}
                  <span className={"field" + (m.is_enterprise_admin ? " accent" : "")}>
                    <span className="v">{ROLE_LABEL[m.primary_role ?? "member"]}</span>
                  </span>
                  <span className="src">{m.email}</span>
                </div>
                <div className="desc">
                  团队：{m.team_name || "未分组"} · 直属：{m.manager_name || "企业管理员"}
                  {m.status !== "active" ? " · 已停用" : ""}
                </div>
              </div>
              <Status value={m.status} />
              <button type="button" className="btn sm outline" onClick={() => setEdit(m)}>编辑</button>
            </div>
          ))}
          {!members.isLoading && list.length === 0 ? <div className="hint">还没有成员。</div> : null}
          {(() => {
            const cursor = nextCursor ?? members.data?.next ?? "";
            if (!cursor) return null;
            return (
              <button type="button" className="btn sm outline" disabled={loadingMore}
                onClick={() => void loadMore()} style={{ alignSelf: "center", marginTop: 6 }}>
                {loadingMore ? <Spinner /> : null}加载更多
              </button>
            );
          })()}
        </div>
      </div>

      {edit && (
        <MemberDrawer member={edit} teams={teamList} isEA={isEA} isSelf={edit.id === session?.member.id}
          onClose={() => setEdit(null)}
          onSaved={() => { invalidate(); setEdit(null); }} onErr={setErr} />
      )}
      {creating && (
        <CreateMemberModal teams={teamList} admins={list.filter((m) => m.is_admin && m.status === "active")}
          isEA={isEA} onClose={() => setCreating(false)}
          onDone={() => { invalidate(); setCreating(false); }} onErr={setErr} />
      )}
      {teamsOpen && (
        <TeamManagerModal teams={teamList} admins={list.filter((m) => m.is_admin && m.status === "active")} isEA={isEA}
          onClose={() => setTeamsOpen(false)} onChanged={() => invalidate()} onErr={setErr} />
      )}
    </>
  );
}

// fetchMembersPage 是 qk.members 的**唯一**取数形状：同一个 cache key 绝不允许两种返回值，
// 否则先跑的那次决定类型，另一处按旧形状读就崩（抽屉里曾这样炸过）。
async function fetchMembersPage(after?: string) {
  const res = await api.GET("/admin/members", { params: { query: { limit: 200, ...(after ? { after } : {}) } } });
  const data = unwrap(res);
  return { items: data, next: res.response?.headers.get("X-Next-Cursor") ?? "" };
}

function MemberDrawer({ member, teams, isEA, isSelf, onClose, onSaved, onErr }: {
  member: Member;
  teams: Team[];
  isEA: boolean;
  isSelf: boolean;
  onClose: () => void;
  onSaved: () => void;
  onErr: (s: string) => void;
}) {
  const invalidate = useInvalidate();
  const [role, setRole] = useState<string>(member.primary_role ?? "member");
  const roleLocked = isSelf;
  const [manager, setManager] = useState(member.manager_id ?? "");
  const [team, setTeam] = useState(member.team_name ?? "");
  const [busy, setBusy] = useState("");
  const [confirmDisable, setConfirmDisable] = useState(false);
  const admins = useQuery({ queryKey: qk.members, queryFn: () => fetchMembersPage() });
  const adminOptions = (admins.data?.items ?? [])
    .filter((m) => m.is_admin && m.status === "active" && m.id !== member.id)
    .map((m) => ({ value: m.id ?? "", label: m.display_name ?? "", sub: ROLE_LABEL[m.primary_role ?? "member"] }));

  // 串行提交：任何一个失败就停，避免「角色已改、团队名被拒」的半截状态只报一个错。
  const save = async () => {
    setBusy("save");
    const id = member.id ?? "";
    const steps: [boolean, () => Promise<{ error?: unknown }>][] = [
      [!roleLocked && role !== (member.primary_role ?? "member"), () =>
        api.PUT("/admin/members/{id}/roles", { params: { path: { id } }, body: { roles: [role] as ("member" | "admin" | "enterprise_admin")[] } })],
      [manager !== (member.manager_id ?? ""), () =>
        api.PUT("/admin/members/{id}/manager", { params: { path: { id } }, body: { manager_id: manager } })],
      [team !== (member.team_name ?? ""), () =>
        api.PUT("/admin/members/{id}/team", { params: { path: { id } }, body: { team_name: team, create_team: false } })],
    ];
    for (const [needed, call] of steps) {
      if (!needed) continue;
      const res = await call();
      if (res.error) {
        setBusy("");
        onErr(errText(res.error));
        return;
      }
    }
    setBusy("");
    invalidate();
    onSaved();
  };

  const toggleStatus = async () => {
    setBusy("status");
    const next = member.status === "active" ? "disabled" : "active";
    const res = await api.PUT("/admin/members/{id}/status", { params: { path: { id: member.id ?? "" } }, body: { status: next } });
    setBusy("");
    setConfirmDisable(false);
    if (res.error) {
      onErr(errText(res.error));
      return;
    }
    invalidate();
    onSaved();
  };

  return (
    <>
      <Modal title={`编辑 ${member.display_name}`} onClose={onClose} width={520}
        footer={
          <>
            <button type="button" className="btn outline" onClick={onClose}>取消</button>
            <button type="button" className="btn primary" disabled={busy !== ""} onClick={() => void save()}>
              {busy === "save" ? <Spinner /> : null}保存
            </button>
          </>
        }>
        <div className="editor">
          <label>角色</label>
          {isSelf ? (
            <span className="hint">{ROLE_LABEL[role]}（不能修改自己的角色）</span>
          ) : (
            <Combobox value={role} options={[
              { value: "member", label: ROLE_LABEL.member },
              { value: "admin", label: ROLE_LABEL.admin },
              ...(isEA ? [{ value: "enterprise_admin", label: ROLE_LABEL.enterprise_admin }] : []),
            ]} onChange={setRole} countSuffix="" />
          )}
          <label>直属管理员</label>
          <Combobox value={manager} options={adminOptions} onChange={setManager}
            placeholder="留空 = 由企业管理员兜底审批" emptyText="没有可选管理员" />
          <label>团队</label>
          <Combobox value={team} options={teams.map((t) => ({ value: t.name ?? "", label: t.name ?? "", count: t.member_count }))}
            onChange={setTeam} placeholder="未分组" emptyText="还没有团队，先在「管理团队」里创建" />
          <div className="hint">团队是扁平一层：团队负责人（管理员）审批本团队的发布/绑定/共享申请。</div>
          {(member.roles?.length ?? 0) > 1 ? (
            <div className="hint">该成员存在历史多角色（{(member.roles ?? []).join(" / ")}）：保存后收敛为单选角色。</div>
          ) : null}
          {!isSelf && (
            <div className="bar" style={{ marginTop: 6 }}>
              <button type="button" className="btn sm outline" disabled={busy !== ""} onClick={() => setConfirmDisable(true)}>
                {member.status === "active" ? "停用账号" : "启用账号"}
              </button>
              <span className="hint">停用会立即递增 perm_epoch，旧 Token 1 秒内失效。</span>
            </div>
          )}
        </div>
      </Modal>
      {confirmDisable && member.status === "active" && (
        <ConfirmModal title="停用账号" body={`停用 ${member.display_name} 后其登录立即失效，名下待办回流企业管理员池。`}
          danger busy={busy === "status"} onCancel={() => setConfirmDisable(false)} onConfirm={() => void toggleStatus()} />
      )}
    </>
  );
}

function CreateMemberModal({ teams, admins, isEA, onClose, onDone, onErr }: {
  teams: Team[];
  admins: Member[];
  isEA: boolean;
  onClose: () => void;
  onDone: () => void;
  onErr: (s: string) => void;
}) {
  const [email, setEmail] = useState("");
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const [role, setRole] = useState<string>("member");
  const [manager, setManager] = useState("");
  const [team, setTeam] = useState("");
  const [busy, setBusy] = useState(false);

  const submit = async () => {
    setBusy(true);
    const res = await api.POST("/admin/members", {
      body: { email, display_name: name, password, role: role as "member" | "admin" | "enterprise_admin", manager_id: manager, team_name: team },
    });
    setBusy(false);
    if (res.error) {
      onErr(errText(res.error));
      return;
    }
    onDone();
  };

  return (
    <Modal title="新建成员" onClose={onClose} width={520}
      footer={
        <>
          <button type="button" className="btn outline" onClick={onClose}>取消</button>
          <button type="button" className="btn primary" disabled={busy || !email.trim() || password.length < 8} onClick={() => void submit()}>
            {busy ? <Spinner /> : null}创建
          </button>
        </>
      }>
      <div className="editor">
        <label>邮箱</label>
        <input className="inp" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="name@company.com" autoComplete="off" />
        <label>真实姓名</label>
        <input className="inp" value={name} onChange={(e) => setName(e.target.value)} placeholder="2~30 字" />
        <label>初始密码</label>
        <input className="inp" type="password" value={password} onChange={(e) => setPassword(e.target.value)} placeholder="至少 8 位" autoComplete="new-password" />
        <label>角色</label>
        <Combobox value={role} options={[
          { value: "member", label: ROLE_LABEL.member },
          ...(isEA ? [{ value: "admin", label: ROLE_LABEL.admin }, { value: "enterprise_admin", label: ROLE_LABEL.enterprise_admin }] : []),
        ]} onChange={setRole} countSuffix="" />
        <label>直属管理员</label>
        <Combobox value={manager} options={admins.map((m) => ({ value: m.id ?? "", label: m.display_name ?? "" }))}
          onChange={setManager} placeholder="留空 = 企业管理员" emptyText="没有可选管理员" />
        <label>团队</label>
        <Combobox value={team} options={teams.map((t) => ({ value: t.name ?? "", label: t.name ?? "" }))}
          onChange={setTeam} placeholder="留空 = 继承直属管理员团队" emptyText="还没有团队" />
      </div>
    </Modal>
  );
}

function TeamManagerModal({ teams, admins, isEA, onClose, onChanged, onErr }: {
  teams: Team[];
  admins: Member[];
  isEA: boolean;
  onClose: () => void;
  onChanged: () => void;
  onErr: (s: string) => void;
}) {
  const invalidate = useInvalidate();
  const [name, setName] = useState("");
  const [leader, setLeader] = useState("");
  const [busy, setBusy] = useState(false);
  const [del, setDel] = useState<Team | null>(null);
  const [transfer, setTransfer] = useState("");
  const adminOptions = useMemo(
    () => admins.map((m) => ({ value: m.id ?? "", label: m.display_name ?? "" })),
    [admins],
  );

  const create = async () => {
    setBusy(true);
    const res = await api.POST("/admin/teams", { body: { name: name.trim(), leader_id: leader } });
    setBusy(false);
    if (res.error) {
      onErr(errText(res.error));
      return;
    }
    setName("");
    setLeader("");
    invalidate();
    onChanged();
  };

  const remove = async () => {
    if (!del) return;
    setBusy(true);
    const res = await api.DELETE("/admin/teams/{id}", {
      params: { path: { id: del.id ?? "" } },
      body: { transfer_to: transfer },
    });
    setBusy(false);
    setDel(null);
    if (res.error) {
      onErr(errText(res.error));
      return;
    }
    invalidate();
    onChanged();
  };

  return (
    <>
      <Modal title="管理团队" onClose={onClose} width={620}
        footer={<button type="button" className="btn outline" onClick={onClose}>关闭</button>}>
        <div className="bar" style={{ gap: 8 }}>
          <input className="inp" value={name} onChange={(e) => setName(e.target.value)} placeholder="新团队名称（2~40 字）" />
          <Combobox value={leader} options={adminOptions} onChange={setLeader} placeholder="负责人（可选）" countSuffix="" />
          <button type="button" className="btn primary" disabled={busy || name.trim().length < 2} onClick={() => void create()}>
            {busy ? <Spinner /> : <Plus size={13} />}创建
          </button>
        </div>
        <div className="card-b" style={{ gap: 6, marginTop: 10 }}>
          {teams.map((t) => (
            <div className="perm-item" key={t.id}>
              <div className="meta">
                <div className="lbl">{t.name}<span className="src">{t.member_count ?? 0} 人</span></div>
                <div className="desc">
                  负责人：{t.leader_name || "未指定"}
                  {t.description ? ` · ${t.description}` : ""}
                </div>
              </div>
              {isEA && (
                <button type="button" className="btn sm outline danger" onClick={() => { setDel(t); setTransfer(""); }}>
                  <Trash size={12} />删除
                </button>
              )}
            </div>
          ))}
          {teams.length === 0 ? <div className="hint">还没有团队。</div> : null}
        </div>
      </Modal>
      {del && (
        <Modal title={`删除团队「${del.name}」`} onClose={() => setDel(null)} width={460}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setDel(null)}>取消</button>
              <button type="button" className="btn primary danger" disabled={busy} onClick={() => void remove()}>
                {busy ? <Spinner /> : null}确认删除
              </button>
            </>
          }>
          <div className="hint">若团队下仍有成员，请先选择迁移目标（否则删除会被拒绝）。</div>
          <Combobox value={transfer} options={teams.filter((t) => t.id !== del.id).map((t) => ({ value: t.name ?? "", label: t.name ?? "" }))}
            onChange={setTransfer} placeholder="迁移到（可选）" emptyText="没有其他团队" />
        </Modal>
      )}
    </>
  );
}
