import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { Bolt, Copy, Plug, Plus, Search, Trash, Users } from "../ui/icons";
import { ConfirmModal, CopyText, Empty, ErrBar, Modal, PROVIDER_LABEL, Req, Seg, Spinner, Status } from "../ui/kit";

type Channel = components["schemas"]["Channel"];
type Provider = "feishu" | "dingtalk" | "webhook";

const SECRET_FIELD: Record<Provider, { key: string; label: string; hint: string }> = {
  feishu: { key: "encrypt_key", label: "Encrypt Key", hint: "飞书开放平台 → 事件订阅 → Encrypt Key" },
  dingtalk: { key: "app_secret", label: "App Secret", hint: "钉钉开放平台 → 机器人 → App Secret" },
  webhook: { key: "signing_secret", label: "签名密钥", hint: "通用 Webhook 的 HMAC 签名密钥（X-StaffBot-Signature）" },
};

export function AdminChannelsPage() {
  const invalidate = useInvalidate();
  const channels = useQuery({
    queryKey: qk.channels,
    queryFn: async () => unwrap(await api.GET("/channels")),
  });
  const data = channels.data;
  const error = channels.error;
  const groups = useQuery({ queryKey: ["channels", "groups"], queryFn: async () => unwrap(await api.GET("/channels/groups")) });
  // 权威分组字典：绑定的下拉只允许真实存在的团队名（拼错会让群静默只剩公开资料）。
  const teams = useQuery({ queryKey: qk.teams, queryFn: async () => unwrap(await api.GET("/teams")) });
  const teamNames = (teams.data ?? []).map((t) => t.name ?? "").filter(Boolean);
  const bindings = useQuery({ queryKey: ["channels", "bindings"], queryFn: async () => unwrap(await api.GET("/channels/bindings")) });
  const notify = useQuery({ queryKey: ["notify", "configs"], queryFn: async () => unwrap(await api.GET("/notify/configs")) });
  const [channelID, setChannelID] = useState("");
  const [groupChatID, setGroupChatID] = useState("");
  const [groupName, setGroupName] = useState("");
  const [notifyChat, setNotifyChat] = useState("");
  const [adding, setAdding] = useState(false);
  const [provider, setProvider] = useState<Provider>("feishu");
  const [tenantID, setTenantID] = useState("");
  const [secret, setSecret] = useState("");
  const [replyURL, setReplyURL] = useState("");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");
  const [q, setQ] = useState("");
  const [del, setDel] = useState<Channel | null>(null);
  const [confirmToggle, setConfirmToggle] = useState<Channel | null>(null);

  const create = async () => {
    if (!tenantID.trim() || !secret.trim()) {
      setErr("请填写渠道标识与密钥");
      return;
    }
    setBusy("create");
    setErr("");
    const creds: Record<string, string> = { [SECRET_FIELD[provider].key]: secret.trim() };
    if (replyURL.trim()) creds.reply_url = replyURL.trim();
    const res = await api.POST("/channels", {
      body: {
        provider,
        provider_tenant_id: tenantID.trim(),
        status: "active",
        credentials_json: JSON.stringify(creds),
      },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setAdding(false);
    setTenantID(""); setSecret(""); setReplyURL("");
    setMsg("渠道已添加");
    invalidate();
  };

  const toggle = async (c: Channel) => {
    setBusy(c.channel_id ?? "");
    setErr("");
    setMsg("");
    const res = await api.PUT("/channels/{id}", {
      params: { path: { id: c.channel_id ?? "" } },
      body: { status: c.status === "active" ? "disabled" : "active" },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg(c.status === "active" ? "渠道已停用" : "渠道已启用");
    invalidate();
  };

  const remove = async (c: Channel) => {
    setBusy(c.channel_id ?? "");
    setErr("");
    setMsg("");
    const res = await api.DELETE("/channels/{id}", { params: { path: { id: c.channel_id ?? "" } } });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setDel(null);
    setMsg("渠道已删除");
    invalidate();
  };

  const needle = q.trim().toLowerCase();
  const filtered = (data ?? []).filter((c) => {
    if (!needle) return true;
    const hay = `${PROVIDER_LABEL[c.provider ?? ""] ?? ""} ${c.provider_tenant_id ?? ""} ${c.webhook_url ?? ""}`.toLowerCase();
    return hay.includes(needle);
  });

  if (channels.isLoading && !data) return <div className="list"><div className="empty"><Spinner /></div></div>;

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">IM 渠道接入</div>
          <div className="hint" style={{ marginTop: 2 }}>把 Webhook 地址配置到对应平台的事件订阅，Agent 即可在群里被 @ 唤醒。</div>
        </div>
        <div className="page-tools">
          <button type="button" className="btn primary" onClick={() => setAdding(true)}><Plus size={14} />添加渠道</button>
        </div>
      </div>

      <div className="toolbar">
        <div className="search">
          <Search size={14} />
          <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索渠道标识 / 平台 / Webhook" spellCheck={false} />
        </div>
        <div className="spacer" />
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />
      <ErrBar text={error?.message ?? ""} onClose={() => void channels.refetch()} />

      <div className="connector-grid">
        {filtered.length === 0 ? (
          <div style={{ gridColumn: "1 / -1" }}>
            <Empty icon={<Plug size={28} />} title="还没有接入渠道" hint="添加飞书、钉钉或通用 Webhook 渠道后即可绑定到 Agent"
              action={<button type="button" className="btn primary" onClick={() => setAdding(true)}><Plus size={14} />添加渠道</button>} />
          </div>
        ) : (
          filtered.map((c) => (
            <div className="connector" key={c.channel_id}>
              <div className="top">
                <span className="glyph"><Plug size={15} /></span>
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={{ fontSize: 13, fontWeight: 600 }}>
                    {PROVIDER_LABEL[c.provider ?? ""] ?? c.provider}
                    <span className="hint" style={{ marginLeft: 6, fontWeight: 400 }}>{c.provider_tenant_id ?? "—"}</span>
                  </div>
                  <div className="hint mono" style={{ fontSize: 10.5 }}>{c.channel_id?.slice(0, 8)}</div>
                </div>
                <Status value={c.status === "active" ? "active" : "disabled"} text={c.status === "active" ? "在线" : "已停用"} />
              </div>
              <div className="webhook">
                {c.webhook_url
                  ? <CopyText text={c.webhook_url} label={c.webhook_url.replace(/^https?:\/\/[^/]+/, "")} />
                  : <span className="hint">未生成 Webhook 地址</span>}
              </div>
              <div className="bar" style={{ justifyContent: "flex-end" }}>
                {busy === c.channel_id ? <Spinner /> : (
                  <>
                    <button type="button" className="btn sm" onClick={() => setConfirmToggle(c)}>
                      {c.status === "active" ? "停用" : "启用"}
                    </button>
                    <button type="button" className="btn sm danger" onClick={() => setDel(c)} title="删除渠道">
                      <Trash size={13} />删除
                    </button>
                  </>
                )}
              </div>
            </div>
          ))
        )}
      </div>

      {confirmToggle && (
        <ConfirmModal
          title={confirmToggle.status === "active" ? "停用渠道" : "启用渠道"}
          body={
            confirmToggle.status === "active"
              ? <>停用「{PROVIDER_LABEL[confirmToggle.provider ?? ""]} · {confirmToggle.provider_tenant_id}」后，该渠道收到的群聊 @ 消息与审批卡片回调会<b className="danger-text">立即中断</b>。</>
              : <>重新启用「{PROVIDER_LABEL[confirmToggle.provider ?? ""]} · {confirmToggle.provider_tenant_id}」？启用后平台回调会立刻恢复。</>
          }
          warning={confirmToggle.status === "active"
            ? <>正在使用该渠道的 Agent 会收不到任何消息，请在停用前通知相关负责人。</>
            : undefined}
          confirmText={confirmToggle.status === "active" ? "停用渠道" : "启用渠道"}
          danger={confirmToggle.status === "active"}
          busy={busy !== ""}
          onCancel={() => setConfirmToggle(null)}
          onConfirm={() => { const c = confirmToggle; setConfirmToggle(null); void toggle(c); }}
        />
      )}

      {del && (
        <ConfirmModal
          title="删除渠道"
          body={<>删除「{PROVIDER_LABEL[del.provider ?? ""] ?? del.provider} · {del.provider_tenant_id}」及其全部派生数据。</>}
          warning={<>将<b className="danger-text">永久删除</b>该渠道的绑定关系、会话记录、消息映射与 Webhook 地址，无法恢复。</>}
          confirmText="删除渠道"
          danger
          busy={busy !== ""}
          onCancel={() => setDel(null)}
          onConfirm={() => void remove(del)}
        />
      )}

      {adding && (
        <Modal
          title="添加渠道"
          onClose={() => setAdding(false)}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setAdding(false)}>取消</button>
              <button type="button" className="btn primary" disabled={busy === "create"} onClick={() => void create()}>
                {busy === "create" ? <Spinner /> : <Copy size={13} />}创建并生成 Webhook
              </button>
            </>
          }
        >
          <Seg<Provider>
            value={provider}
            onChange={setProvider}
            options={[
              { value: "feishu", label: "飞书" },
              { value: "dingtalk", label: "钉钉" },
              { value: "webhook", label: "通用 Webhook" },
            ]}
          />
          <div className="editor">
            <label>渠道标识 <Req /></label>
            <input className="inp" value={tenantID} onChange={(e) => setTenantID(e.target.value)}
              placeholder="租户内唯一，例如 east-ops" spellCheck={false} autoFocus />
            <label>{SECRET_FIELD[provider].label} <Req /></label>
            <input className="inp" value={secret} onChange={(e) => setSecret(e.target.value)}
              placeholder={SECRET_FIELD[provider].hint} spellCheck={false} />
            <label>回调地址</label>
            <input className="inp" value={replyURL} onChange={(e) => setReplyURL(e.target.value)}
              placeholder="选填：调试时转发到的 HTTP 地址" spellCheck={false} />
          </div>
          <div className="hint">创建后会生成唯一的 Webhook 地址，请复制到对应平台的「事件订阅」处，并开启消息接收事件。</div>
        </Modal>
      )}

      {/* ---------- 机器人设置：已加入的群 / 我的 IM 绑定 / 审批通知出口 ---------- */}
      <div className="card" style={{ marginTop: 14 }}>
        <div className="card-h">
          <b>机器人设置</b>
          <span className="right bar" style={{ gap: 8 }}>
            <select className="inp" style={{ height: 32, width: 200, fontSize: 13 }} value={channelID} onChange={(e) => setChannelID(e.target.value)}>
              <option value="">选择渠道</option>
              {(data ?? []).map((c) => (
                <option key={c.channel_id} value={c.channel_id}>
                  {(PROVIDER_LABEL[c.provider ?? ""] ?? c.provider) + " · " + (c.provider_tenant_id ?? c.channel_id?.slice(0, 8) ?? "")}
                </option>
              ))}
            </select>
          </span>
        </div>
        <div className="card-b" style={{ gap: 12 }}>
          <div className="hint">把机器人拉进飞书群后，在此登记群标识即可作为审批通知接收群或 @ 触发目标。</div>
          <div className="split" style={{ gap: 14 }}>
            <div className="stack" style={{ gap: 8 }}>
              <div className="group-head" style={{ padding: 0 }}><span className="t">机器人已加入的群</span></div>
              {(groups.data ?? []).length === 0 ? (
                <div className="hint">还没有登记群。请在飞书侧把机器人拉进群，然后在这里填写群 chat_id 与名称。</div>
              ) : (
                <div className="kb-list">
                  {(groups.data ?? []).map((g) => (
                    <div key={g.id} className="kb-item">
                      <span className="kb-ic"><Users size={13} /></span>
                      <span className="kb-main">
                        <b>{g.name || g.chat_id}</b>
                        <span className="hint mono">{g.chat_id} · {g.require_mention ? "需 @ 唤醒" : "全量接收"}</span>
                      </span>
                      {/* 群归属部门：绑了之后群聊检索只认该部门共享资料（跨部门成员的
                          内部文档不会流进这个群）。留空 = 回退到「提问人所在团队」。 */}
                      <select className="inp" style={{ maxWidth: 150 }} value={g.team_name ?? ""}
                        onChange={async (e) => {
                          const team = e.target.value;
                          const res = await api.PUT("/channels/{channel_id}/group-bindings/{chat_id}/team", {
                            params: { path: { channel_id: g.channel_id ?? "", chat_id: g.chat_id ?? "" } },
                            body: { team_name: team },
                          });
                          if (res.error) { setErr(errText(res.error)); return; }
                          void groups.refetch();
                        }}>
                        <option value="">不绑定部门</option>
                        {teamNames.map((t) => <option key={t} value={t}>{t}</option>)}
                      </select>
                      <button type="button" className="btn sm outline"
                        onClick={async () => {
                          const res = await api.DELETE("/channels/groups/{id}", { params: { path: { id: g.id } } });
                          if (!res.response.ok) { setErr("删除失败，请刷新后重试"); return; }
                          void groups.refetch();
                        }}>移除</button>
                    </div>
                  ))}
                </div>
              )}
              <div className="kb-feishu">
                <div className="field-stack" style={{ flex: 1 }}>
                  <label>登记一个群</label>
                  <input className="inp" value={groupChatID} onChange={(e) => setGroupChatID(e.target.value)}
                    placeholder="chat_id，例如 oc_5f1a…" spellCheck={false} />
                </div>
                <div className="field-stack" style={{ flex: 1 }}>
                  <label>群名称</label>
                  <input className="inp" value={groupName} onChange={(e) => setGroupName(e.target.value)}
                    placeholder="例如：运维值班群" />
                </div>
                <button type="button" className="btn outline"
                  disabled={!groupChatID.trim() || !channelID}
                  onClick={async () => {
                    if (!channelID) { setErr("请先选择一个渠道"); return; }
                    const res = await api.POST("/channels/groups", {
                      body: { channel_id: channelID, chat_id: groupChatID.trim(), name: groupName.trim(), require_mention: true },
                    });
                    if (res.error) { setErr(errText(res.error)); return; }
                    setGroupChatID(""); setGroupName("");
                    void groups.refetch();
                  }}>
                  <Plus size={13} />仅登记
                </button>
                <button type="button" className="btn"
                  disabled={!groupChatID.trim() || !channelID}
                  title="以飞书应用身份把自己加进该群（需要 im:chat 写权限）"
                  onClick={async () => {
                    if (!channelID) { setErr("请先选择一个渠道"); return; }
                    setErr("");
                    const res = await api.POST("/channels/groups/join", {
                      body: { channel_id: channelID, chat_id: groupChatID.trim(), name: groupName.trim() },
                    });
                    if (res.error) { setErr(errText(res.error)); return; }
                    setGroupChatID(""); setGroupName("");
                    void groups.refetch();
                  }}>
                  <Users size={13} />邀请机器人入群
                </button>
              </div>
            </div>

            <div className="stack" style={{ gap: 8 }}>
              <div className="group-head" style={{ padding: 0 }}><span className="t">我的 IM 身份</span></div>
              {(bindings.data ?? []).length === 0 ? (
                <div className="hint">尚未绑定。在群里 @ 机器人并按引导完成绑定后，审批通知才能定向推给你。</div>
              ) : (
                (bindings.data ?? []).map((b) => (
                  <div key={b.channel_id} className="kv">
                    <span>{PROVIDER_LABEL[b.provider ?? ""] ?? b.provider}</span>
                    <b className="mono">{b.provider_user_id}</b>
                  </div>
                ))
              )}
              <div className="hint">审批卡片只发给已绑定的成员；未绑定会返回失败并记审计，不会静默群发。</div>
            </div>
          </div>

          <div className="divider" />

          <div className="stack" style={{ gap: 8 }}>
            <div className="bar">
              <div className="group-head" style={{ padding: 0 }}><span className="t">审批通知出口</span></div>
              <span className="hint left">审批提交通知审批人；审批结果通知申请人</span>
            </div>
            {(notify.data ?? []).length === 0 ? (
              <div className="hint">还没有配置。配一条后，管理员会在 IM 里收到待审批卡片，申请人会收到结果卡片。</div>
            ) : (
              <div className="kb-list">
                {(notify.data ?? []).map((n) => (
                  <div key={n.id} className="kb-item">
                    <span className="kb-ic"><Bolt size={13} /></span>
                    <span className="kb-main">
                      <b>{n.chat_name || n.chat_id || "（私聊推送）"}</b>
                      <span className="hint">
                        {n.on_approval_created ? "提交通知" : "不通知提交"} · {n.on_approval_decided ? "结果通知" : "不通知结果"} · {n.enabled ? "启用" : "停用"}
                      </span>
                    </span>
                    <button type="button" className="btn sm outline"
                      onClick={async () => {
                        const res = await api.DELETE("/notify/configs/{id}", { params: { path: { id: n.id ?? "" } } });
                        if (!res.response.ok) { setErr("删除失败，请刷新后重试"); return; }
                        void notify.refetch();
                      }}>删除</button>
                  </div>
                ))}
              </div>
            )}
            <div className="kb-feishu">
              <div className="field-stack" style={{ flex: 1 }}>
                <label>输出到群（留空 = 按成员私聊）</label>
                <select className="inp" value={notifyChat} onChange={(e) => setNotifyChat(e.target.value)}>
                  <option value="">按成员私聊（推荐）</option>
                  {(groups.data ?? []).map((g) => (
                    <option key={g.id} value={g.chat_id}>{g.name || g.chat_id}</option>
                  ))}
                </select>
              </div>
              <button type="button" className="btn primary" disabled={!channelID}
                onClick={async () => {
                  if (!channelID) { setErr("请先选择一个渠道"); return; }
                  const res = await api.POST("/notify/configs", {
                    body: { channel_id: channelID, chat_id: notifyChat, chat_name: "",
                      on_approval_created: true, on_approval_decided: true, enabled: true },
                  });
                  if (res.error) { setErr(errText(res.error)); return; }
                  void notify.refetch();
                }}>
                <Plus size={13} />添加通知出口
              </button>
            </div>
          </div>
        </div>
      </div>
    </>
  );
}
