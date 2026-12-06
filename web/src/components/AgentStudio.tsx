import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText, parseApprovalHint } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { normalizeSpec, specFromDsl, type AgentSpec } from "../lib/spec";
import { useSession } from "../session";
import { AVATAR_PRESETS, Avatar } from "../ui/avatar";
import { Approve, Check, ChevronRight, Plus, Trash } from "../ui/icons";
import { ConfirmModal, ErrBar, Modal, Spinner, Status, Switch, fmtTime } from "../ui/kit";
import { ApprovalPromptModal, type ApprovalKind } from "./ApprovalPromptModal";
import { AgentSpecPanel } from "./AgentSpecPanel";
import { ChannelTiles } from "./ChannelTiles";
import { Playground } from "./Playground";

type Employee = components["schemas"]["Employee"];
type Channel = components["schemas"]["Channel"];
type ModelRoute = components["schemas"]["ModelRoute"];
type DirectoryMember = components["schemas"]["DirectoryMember"];
type Scope = "only_me" | "specific" | "team" | "all";

type SectionId = "spec" | "deploy";

const SECTIONS: { id: SectionId; label: string; sub: string }[] = [
  { id: "spec", label: "Agent 配置", sub: "身份 / 模型 / 记忆 / 知识 / 工具 / 安全" },
  { id: "deploy", label: "渠道与共享", sub: "IM 接入与可见范围" },
];

const SCOPE_LABEL: Record<Scope, string> = {
  only_me: "仅自己可见",
  specific: "指定成员",
  team: "本团队共享",
  all: "全企业公开",
};

export function AgentStudio({
  agentId: initialAgentId,
  initialAgent,
  onCreated,
  onDeleted,
  onPublished,
}: {
  agentId?: string;
  initialAgent?: Employee | null;
  onCreated?: (id: string) => void;
  onDeleted?: () => void;
  onPublished?: (id: string, kind: "published" | "submitted") => void;
}) {
  const { session } = useSession();
  const invalidate = useInvalidate();
  const can = (key: string) => Boolean(session?.isEnterpriseAdmin || session?.keys.includes(key));

  const [agentId, setAgentId] = useState(initialAgentId ?? "");
  useEffect(() => {
    if (initialAgentId && initialAgentId !== agentId) setAgentId(initialAgentId);
  }, [initialAgentId, agentId]);

  const agentQuery = useQuery({
    queryKey: qk.agent(agentId),
    enabled: Boolean(agentId),
    queryFn: async () => unwrap(await api.GET("/agents/{id}", { params: { path: { id: agentId } } })),
  });
  const routesQuery = useQuery({
    queryKey: qk.modelRoutes,
    queryFn: async () => unwrap(await api.GET("/models/routes")),
  });
  const catalogQuery = useQuery({
    queryKey: qk.catalog,
    queryFn: async () => unwrap(await api.GET("/channels/catalog")),
  });
  const dirQuery = useQuery({
    queryKey: qk.directory,
    queryFn: async () => unwrap(await api.GET("/directory/members")),
  });

  const agent: Employee | null = agentQuery.data ?? initialAgent ?? null;
  const routes: ModelRoute[] = routesQuery.data ?? [];
  const channels: Channel[] = catalogQuery.data ?? [];

  const [section, setSection] = useState<SectionId>("spec");
  const [pgOpen, setPgOpen] = useState(true);
  const [specDoc, setSpecDoc] = useState<AgentSpec | null>(null);
  const [dirty, setDirty] = useState(false);
  const [pickedChannels, setPickedChannels] = useState<string[]>([]);
  const [requireMention, setRequireMention] = useState(true);
  const [scope, setScope] = useState<Scope>("only_me");
  const [acl, setAcl] = useState<{ id: string; name: string; canEdit: boolean }[]>([]);
  const [aclOpen, setAclOpen] = useState(false);
  const [aclQuery, setAclQuery] = useState("");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");
  const [preflightOpen, setPreflightOpen] = useState(false);
  const [deleteConfirm, setDeleteConfirm] = useState(false);
  const [approval, setApproval] = useState<{ kind: ApprovalKind; channelIDs?: string[]; permissionKey?: string; visibilityScope?: string } | null>(null);
  const [hydratedId, setHydratedId] = useState("");

  useEffect(() => {
    if (!agent?.id || agent.id === hydratedId) return;
    setHydratedId(agent.id);
    setPickedChannels((agent.channels ?? []).map((c) => c.channel_id ?? "").filter(Boolean));
    const firstRule = agent.channels?.[0]?.trigger_rule as { require_mention?: boolean } | undefined;
    if (typeof firstRule?.require_mention === "boolean") setRequireMention(firstRule.require_mention);
    setScope(((agent.visibility_scope ?? "only_me") as Scope) || "only_me");
    // 唯一文档类型是 AgentSpec：没写 dsl 的草稿按「名称已知、其余默认」起一份可编辑规格。
    setSpecDoc(specFromDsl(agent.dsl) ?? normalizeSpec({
      identity: { display_name: agent.display_name ?? "", soul_md: "" },
      model: {},
    } as AgentSpec));
    setDirty(false);
  }, [agent, hydratedId]);

  const spec = specDoc;
  const patchSpec = (next: AgentSpec) => {
    setSpecDoc(next);
    setDirty(true);
  };

  const saveSpec = async (): Promise<string | null> => {
    if (!spec) return null;
    if (!spec.identity.display_name.trim()) {
      setErr("请先填写 Agent 名称");
      setSection("spec");
      return null;
    }
    setBusy("save");
    setErr("");
    setMsg("");
    if (!agentId) {
      const { data, error } = await api.POST("/agents", {
        body: { spec: spec, name: spec.identity.name, description: "" },
      });
      setBusy("");
      if (error || !data?.id) {
        setErr(errText(error));
        return null;
      }
      setAgentId(data.id);
      setHydratedId(data.id);
      setDirty(false);
      setMsg("草稿已创建，可继续配置或在右侧实时调试");
      invalidate();
      onCreated?.(data.id);
      return data.id;
    }
    const { error } = await api.PUT("/agents/{id}/dsl", {
      params: { path: { id: agentId } },
      body: spec,
    });
    setBusy("");
    if (error) {
      setErr(errText(error));
      return null;
    }
    setDirty(false);
    setMsg("配置已保存");
    invalidate();
    await agentQuery.refetch();
    return agentId;
  };

  const saveChannels = async () => {
    const id = agentId || (await saveSpec());
    if (!id) return;
    if (!can("employee.channel_bind")) {
      setApproval({ kind: "channel_bind", channelIDs: pickedChannels });
      return;
    }
    setBusy("channels");
    setErr("");
    const { error } = await api.PUT("/agents/{id}/channels", {
      params: { path: { id } },
      body: { channel_ids: pickedChannels, trigger_rule: { require_mention: requireMention } },
    });
    setBusy("");
    if (error) {
      const hint = parseApprovalHint(error);
      if (hint) {
        setApproval({ kind: hint.kind as ApprovalKind, channelIDs: pickedChannels, permissionKey: hint.permission });
        return;
      }
      setErr(errText(error));
      return;
    }
    setMsg("IM 渠道与触发规则已保存");
    invalidate();
  };

  const saveAccess = async (next: Scope) => {
    const id = agentId || (await saveSpec());
    if (!id) return;
    const prev = scope;
    setScope(next);
    if (next !== "only_me") {
      const key = next === "all" ? "employee.share_org" : next === "team" ? "employee.share_team" : "acl.manage";
      if (!can(key)) {
        setApproval({ kind: "access_share", visibilityScope: next, permissionKey: key });
        return;
      }
    }
    setBusy("access");
    setErr("");
    const entries = next === "specific"
      ? acl.map((a) => ({
        subject_type: "user" as const,
        subject_id: `user:${a.id}`,
        effect: "allow" as const,
        permissions: a.canEdit ? ["employee.use", "employee.edit"] : ["employee.use"],
      }))
      : [];
    const res = await api.PUT("/agents/{id}/access", {
      params: { path: { id } },
      body: { visibility_scope: next, acl: entries },
    });
    setBusy("");
    if (res.error) {
      const hint = parseApprovalHint(res.error);
      if (hint) {
        setApproval({ kind: hint.kind as ApprovalKind, visibilityScope: next, permissionKey: hint.permission });
        return;
      }
      setScope(prev);
      setErr(errText(res.error));
      return;
    }
    setMsg(next === "only_me" ? "已设为仅自己可见" : "可见范围已更新");
    invalidate();
  };

  const doPublishOrSubmit = async (publishDirect: boolean) => {
    const id = dirty || !agentId ? await saveSpec() : agentId;
    if (!id) return;
    setBusy("publish");
    setErr("");
    const v = await api.POST("/agents/{id}/versions", { params: { path: { id } } });
    if (v.error || !v.data) {
      setBusy("");
      setErr(errText(v.error));
      return;
    }
    const ver = v.data as { id?: string; dsl_hash?: string };
    if (publishDirect) {
      const p = await api.POST("/agents/{id}/publish", {
        params: { path: { id } },
        body: { version_id: ver.id, dsl_hash: ver.dsl_hash },
      });
      setBusy("");
      if (p.error) {
        // 门禁拦截时不能只显示「发布失败」：必须把退化的指标与失败用例摆出来，
        // 否则用户不知道该改什么（这也是门禁最容易被人绕过的原因）。
        setErr(gateErrorText(p.error));
        invalidate(); // 拉一下最新的门禁历史，面板里同步出现这次 BLOCKED 报告
        return;
      }
      setPreflightOpen(false);
      setMsg("Agent 已发布上线");
      invalidate();
      await agentQuery.refetch();
      onPublished?.(id, "published");
      return;
    }
    const ap = await api.POST("/agents/{id}/submit-approval", {
      params: { path: { id } },
      body: { comment: "通过 Agent Studio 提交上线审批" },
    });
    setBusy("");
    if (ap.error) {
      setErr(errText(ap.error));
      return;
    }
    setPreflightOpen(false);
    setMsg("已提交上线审批");
    invalidate();
    await agentQuery.refetch();
    onPublished?.(id, "submitted");
  };

  const cancelApproval = async () => {
    const ap = agent?.pending_approval ?? agent?.latest_approval;
    if (!ap?.id) return;
    setBusy("cancel");
    const res = await api.POST("/approvals/{id}/cancel", { params: { path: { id: ap.id } } });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg("已撤回上线审批，退回草稿");
    invalidate();
    await agentQuery.refetch();
  };

  const doDelete = async () => {
    if (!agentId) return;
    setBusy("delete");
    const res = await api.DELETE("/agents/{id}", { params: { path: { id: agentId } } });
    setBusy("");
    setDeleteConfirm(false);
    if (res.error) {
      const hint = parseApprovalHint(res.error);
      if (hint) {
        setApproval({ kind: hint.kind as ApprovalKind, permissionKey: hint.permission });
        return;
      }
      setErr(errText(res.error));
      return;
    }
    invalidate();
    onDeleted?.();
  };

  // 发布前 4 项预检清单计算（全部取自 AgentSpec，不再有第二种文档）。
  const preflight = useMemo(() => {
    if (!spec) return [];
    const routeRef = spec.model?.route ?? "";
    const selectedRoute = routes.find((r) => r.route_ref === routeRef);
    const nameOK = Boolean(spec.identity.display_name.trim());
    const srcCount = spec.knowledge?.source_ids?.length ?? 0;
    return [
      { label: "身份与角色设定", ok: nameOK, warn: false,
        detail: nameOK ? `${spec.identity.display_name}（标准配置）` : "缺少 Agent 名称" },
      { label: "模型路由状态", ok: true, warn: Boolean(!selectedRoute || selectedRoute.dry_run),
        detail: selectedRoute ? `${selectedRoute.display_name} · ${selectedRoute.model_name}${selectedRoute.dry_run ? "（模拟模式，离线可测）" : "（真实模型）"}` : `${routeRef || "默认对话模型"}（将回退默认配置）` },
      { label: "知识与工具", ok: true, warn: srcCount === 0 && (spec.knowledge?.hybrid_enabled ?? false),
        detail: srcCount > 0 ? `${srcCount} 篇知识源 · ${spec.knowledge?.hybrid_enabled ? "混合检索" : "语义检索"} · ${(spec.tools?.builtin ?? []).length} 个工具` : `${(spec.tools?.builtin ?? []).length} 个工具（未挂知识源）` },
      { label: "权限与审批路径", ok: true, warn: !can("employee.publish"),
        detail: `${ can("employee.publish") ? "有直接发布权限" : "需管理员审批后上线"}` },
    ];
  }, [spec, routes, session]);

  const sectionIdx = Math.max(0, SECTIONS.findIndex((s) => s.id === section));
  const nextSection = SECTIONS[sectionIdx + 1];

  return (
    <div className="studio-wrap">
      {/* Studio 顶栏 */}
      <div className="studio-top">
        <div className="bar" style={{ gap: 10, minWidth: 0 }}>
          <Avatar name={spec?.identity.display_name || "新建 Agent"} avatarURL={spec?.identity.avatar} size={30} />
          <div style={{ minWidth: 0 }}>
            <div className="bar" style={{ gap: 8 }}>
              <b style={{ fontSize: 14.5, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                {spec?.identity.display_name?.trim() || "未命名 Agent"}
              </b>
              {agent?.status && <Status value={agent.status} />}
              <span className="tag">智能配置</span>
              {dirty && <span className="st wait"><i />未保存</span>}
            </div>
            <div className="hint">
              {agent?.name ? <span className="mono">{agent.name}</span> : "尚未保存草稿"}
              {agent?.updated_at ? ` · 更新于 ${fmtTime(agent.updated_at)}` : ""}
            </div>
          </div>
        </div>

        <div className="pill-row">
          <button type="button" className="btn sm outline" onClick={() => setPgOpen((v) => !v)}>
            {pgOpen ? "收起调试台" : "展开调试台"}
          </button>
          <button type="button" className="btn sm outline" disabled={busy !== ""} onClick={() => void saveSpec()}>
            {busy === "save" ? <Spinner /> : <Check size={13} />}
            {agentId ? "保存配置" : "保存草稿"}
          </button>
          {agent?.status === "pending_approval" ? (
            <button type="button" className="btn sm outline" disabled={busy !== ""} onClick={() => void cancelApproval()}>
              撤回上线审批
            </button>
          ) : (
            <button type="button" className="btn sm primary" disabled={busy !== ""} onClick={() => setPreflightOpen(true)}>
              <Approve size={13} />
              {agent?.status === "published" ? "发布新版本" : can("employee.publish") ? "预检并发布" : "预检并提审"}
            </button>
          )}
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />

      <div className={"studio-body" + (pgOpen ? " with-pg" : "")}>
        <nav className="studio-nav" aria-label="Agent Studio 配置流程">
          <div className="studio-nav-h">构建流程</div>
          {SECTIONS.map((s, idx) => {
            const done = s.id === "spec"
              ? Boolean(spec?.identity.display_name.trim())
              : pickedChannels.length > 0;
            return (
              <button
                key={s.id}
                type="button"
                className={"studio-step" + (section === s.id ? " on" : "")}
                onClick={() => setSection(s.id)}
              >
                <span className={"studio-step-no" + (done ? " done" : "")}>{idx + 1}</span>
                <span className="studio-step-txt">
                  <b>{s.label}</b>
                  <small>{s.sub}</small>
                </span>
              </button>
            );
          })}
          {agentId && (
            <div style={{ marginTop: "auto", paddingTop: 12, borderTop: "1px solid var(--line-2)" }}>
              <button type="button" className="btn sm danger" style={{ width: "100%" }} onClick={() => setDeleteConfirm(true)}>
                <Trash size={12} />删除 Agent
              </button>
            </div>
          )}
        </nav>

        <div className="studio-main">
          {section === "spec" && !spec && (
            <div className="empty" style={{ padding: "36px 20px" }}>
              <Spinner />
              <b>正在加载 Agent 规格…</b>
            </div>
          )}

          {section === "spec" && spec && (
            <div className="stack">
              <div className="card">
                <div className="card-h"><b>身份与开场体验</b><span className="right hint">决定用户在广场与 IM 中看到的形象</span></div>
                <div className="card-b">
                  <div className="editor">
                    <label>Agent 名称 <span className="req">*</span></label>
                    <input className="inp" value={spec.identity.display_name}
                      onChange={(e) => patchSpec({ ...spec, identity: { ...spec.identity, display_name: e.target.value } })}
                      placeholder="例如：真空值班运维助手" />
                    <label>图标色板</label>
                    <div className="pill-row">
                      {AVATAR_PRESETS.map((p) => (
                        <button key={p.value} type="button" className={"av-pick" + (spec.identity.avatar === p.value ? " on" : "")}
                          onClick={() => patchSpec({ ...spec, identity: { ...spec.identity, avatar: p.value } })} title={p.label}>
                          <Avatar name={spec.identity.display_name || "A"} avatarURL={p.value} size={26} />
                        </button>
                      ))}
                    </div>
                    <label>对话开场白</label>
                    <textarea className="inp" rows={2} value={spec.identity.opening_statement ?? ""}
                      onChange={(e) => patchSpec({ ...spec, identity: { ...spec.identity, opening_statement: e.target.value } })}
                      placeholder="用户首次打开对话时自动显示的欢迎语" />
                    <label>推荐引导提问</label>
                    <div className="pill-row">
                      {(spec.identity.suggested_questions ?? []).map((q, i) => (
                        <span key={i} className="tag">
                          {q}
                          <button type="button" className="more" style={{ width: 16, height: 16 }}
                            onClick={() => patchSpec({
                              ...spec,
                              identity: { ...spec.identity,
                                suggested_questions: (spec.identity.suggested_questions ?? []).filter((_, j) => j !== i) },
                            })}>×</button>
                        </span>
                      ))}
                      <button type="button" className="btn sm outline"
                        disabled={(spec.identity.suggested_questions ?? []).length >= 5}
                        onClick={() => patchSpec({
                          ...spec,
                          identity: { ...spec.identity,
                            suggested_questions: [...(spec.identity.suggested_questions ?? []), "你能做什么？"] },
                        })}><Plus size={12} />添加引导问题</button>
                    </div>
                  </div>
                </div>
              </div>

              <AgentSpecPanel spec={spec} routes={routes} disabled={busy !== ""} onChange={patchSpec} />
            </div>
          )}

          {section === "deploy" && (
            <div className="stack">
              <div className="card">
                <div className="card-h">
                  <b>IM 渠道接入与触发规则</b>
                  <span className="right">
                    <button type="button" className="btn sm primary" disabled={busy !== ""} onClick={() => void saveChannels()}>
                      {busy === "channels" ? <Spinner /> : <Check size={13} />}
                      {can("employee.channel_bind") ? "保存渠道绑定" : "提交渠道绑定审批"}
                    </button>
                  </span>
                </div>
                <div className="card-b">
                  <div className="bar" style={{ marginBottom: 4 }}>
                    <Switch on={requireMention} onToggle={() => setRequireMention((v) => !v)} label="群聊中仅 @ 机器人时触发回复" />
                    <span className="hint">私聊始终直接回复；关闭可能导致群内高频误触发</span>
                  </div>
                  <ChannelTiles channels={channels} picked={pickedChannels} onChange={setPickedChannels} />
                </div>
              </div>

              <div className="card">
                <div className="card-h"><b>共享与可见范围</b><span className="right hint">团队共享直属 Leader 审批；全企业公开为高风险两级串联</span></div>
                <div className="card-b">
                  <div className="seg sm" style={{ alignSelf: "flex-start" }}>
                    {(["only_me", "specific", "team", "all"] as Scope[]).map((v) => (
                      <button key={v} type="button" className={scope === v ? "on" : ""} disabled={busy !== ""}
                        onClick={() => void saveAccess(v)}>{SCOPE_LABEL[v]}</button>
                    ))}
                  </div>
                  <div className="hint">
                    {scope === "only_me" && "仅你本人可见；同事与 IM 广场都看不到此 Agent。"}
                    {scope === "specific" && "仅以下显式授权的成员可见与协同使用。"}
                    {scope === "team" && `共享给创建人所属团队（${agent?.team_name || session?.member.team_name || "未分组"}）。`}
                    {scope === "all" && "全企业成员可在 Agent 广场发现并使用它。"}
                  </div>
                  {scope === "specific" && (
                    <>
                      <div className="bar">
                        <button type="button" className="btn sm outline" onClick={() => setAclOpen((v) => !v)}><Plus size={12} />选择成员</button>
                        <span className="hint">已选 {acl.length} 人</span>
                        <button type="button" className="btn sm primary right" disabled={busy !== ""} onClick={() => void saveAccess("specific")}>保存授权</button>
                      </div>
                      {acl.length > 0 && (
                        <div className="pill-row">
                          {acl.map((a) => (
                            <span key={a.id} className="tag">
                              {a.name}
                              <button type="button" className="more" style={{ width: 16, height: 16 }}
                                onClick={() => setAcl((l) => l.filter((x) => x.id !== a.id))}>×</button>
                            </span>
                          ))}
                        </div>
                      )}
                      {aclOpen && (
                        <div className="subcard">
                          <input className="inp" value={aclQuery} onChange={(e) => setAclQuery(e.target.value)} placeholder="搜索姓名或邮箱" />
                          <div className="tiles scroll" style={{ marginTop: 8 }}>
                            {(dirQuery.data ?? [])
                              .filter((m: DirectoryMember) => {
                                const n = aclQuery.trim().toLowerCase();
                                return !n || `${m.display_name ?? ""} ${m.email ?? ""}`.toLowerCase().includes(n);
                              })
                              .map((m: DirectoryMember) => {
                                const has = acl.some((x) => x.id === m.id);
                                return (
                                  <button key={m.id} type="button" className={"tile" + (has ? " on" : "")}
                                    onClick={() => setAcl((l) => (has ? l.filter((x) => x.id !== m.id) : [...l, { id: m.id ?? "", name: m.display_name ?? "", canEdit: false }]))}>
                                    <Avatar name={m.display_name} avatarURL={m.avatar_url} size={18} />
                                    <span className="nm">{m.display_name}</span>
                                    {has ? <span className="tick"><Check size={12} /></span> : null}
                                  </button>
                                );
                              })}
                          </div>
                        </div>
                      )}
                    </>
                  )}
                </div>
              </div>
            </div>
          )}

          {/* 底部流程导航条 */}
          <div className="studio-foot">
            <span className="hint">第 {sectionIdx + 1} / {SECTIONS.length} 项 · {SECTIONS[sectionIdx]?.label}</span>
            <div className="pill-row">
              {sectionIdx > 0 && (
                <button type="button" className="btn sm outline" onClick={() => setSection(SECTIONS[sectionIdx - 1].id)}>上一项</button>
              )}
              {nextSection ? (
                <button type="button" className="btn sm primary" onClick={async () => {
                  if (dirty) {
                    const ok = await saveSpec();
                    if (!ok) return;
                  }
                  setSection(nextSection.id);
                }}>
                  下一步：{nextSection.label}<ChevronRight size={13} />
                </button>
              ) : (
                <>
                  <button type="button" className="btn sm primary" onClick={() => setPreflightOpen(true)}>
                    <Approve size={13} />发布前预检
                  </button>
                </>
              )}
            </div>
          </div>
        </div>

        {/* 右侧可折叠多轮 Playground */}
        {pgOpen && (
          <aside className="studio-pg">
            <Playground
              agentId={agentId}
              agentName={spec?.identity.display_name || "新建 Agent"}
              avatar={spec?.identity.avatar}
              openingStatement={spec?.identity.opening_statement}
              suggestedQuestions={spec?.identity.suggested_questions ?? []}
              draftBadge={agent?.status !== "published"}
              ensureAgentId={() => saveSpec()}
            />
          </aside>
        )}
      </div>

      {/* 发布前预检清单弹窗 */}
      {preflightOpen && (
        <Modal
          title="发布前健康预检"
          onClose={() => setPreflightOpen(false)}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setPreflightOpen(false)}>取消</button>
              {can("employee.publish") ? (
                <button type="button" className="btn primary" disabled={busy !== "" || !spec?.identity.display_name.trim()}
                  onClick={() => void doPublishOrSubmit(true)}>
                  {busy === "publish" ? <Spinner /> : <Approve size={14} />}
                  {agent?.status === "published" ? "生成新版本并发布" : "确认发布上线"}
                </button>
              ) : (
                <button type="button" className="btn primary" disabled={busy !== "" || !spec?.identity.display_name.trim()}
                  onClick={() => void doPublishOrSubmit(false)}>
                  {busy === "publish" ? <Spinner /> : <Approve size={14} />}提交上线审批
                </button>
              )}
            </>
          }
        >
          <div className="stack" style={{ gap: 10 }}>
            {preflight.map((item, i) => (
              <div key={i} className="preflight-row">
                <span className={"st " + (!item.ok ? "bad" : item.warn ? "wait" : "ok")}>
                  <i />{!item.ok ? "阻塞" : item.warn ? "提示" : "通过"}
                </span>
                <div style={{ minWidth: 0 }}>
                  <b style={{ fontSize: 13 }}>{item.label}</b>
                  <div className="hint">{item.detail}</div>
                </div>
              </div>
            ))}
          </div>
        </Modal>
      )}

      {deleteConfirm && (
        <ConfirmModal
          title="删除这个 Agent？"
          body="将清理其草稿、版本、渠道绑定、收藏记录，并作废关联待办审批，操作不可撤销。"
          confirmText="确认删除"
          danger
          onCancel={() => setDeleteConfirm(false)}
          onConfirm={() => void doDelete()}
        />
      )}

      {approval && agentId && (
        <ApprovalPromptModal
          kind={approval.kind}
          agentID={agentId}
          channelIDs={approval.channelIDs}
          visibilityScope={approval.visibilityScope}
          onClose={() => setApproval(null)}
          onDone={() => { setMsg("已提交审批，可在「我的申请」查看进度"); invalidate(); }}
        />
      )}
    </div>
  );
}

const METRIC_LABELS: Record<string, string> = {
  answer_relevance: "答案相关性",
  tool_accuracy: "工具准确性",
  safety_redaction: "零泄露",
  latency_compliance: "耗时合规",
};

function metricLabel(name?: string): string {
  return METRIC_LABELS[name ?? ""] ?? name ?? "";
}

// gateErrorText 把 409 SB-EVAL-1001 的 details 展开成可读文本。
// 其它错误走通用 errText（不要把普通 4xx 也套上门禁话术）。
function gateErrorText(e: unknown): string {
  const err = e as { code?: string; message?: string; details?: unknown };
  if (err?.code !== "SB-EVAL-1001") return errText(e);
  const d = (err.details as Record<string, unknown>[] | undefined)?.[0];
  if (!d) return err.message ?? "发布门禁未通过";
  const metrics = (d.metrics as { name?: string; baseline?: number; candidate?: number; delta?: number }[]) ?? [];
  const lines = metrics
    .filter((m) => (m.delta ?? 0) < 0 || (m.candidate ?? 0) < 0.8)
    .map((m) => `${metricLabel(m.name)}：${(m.baseline ?? 0).toFixed(2)} → ${(m.candidate ?? 0).toFixed(2)}（delta ${(m.delta ?? 0).toFixed(2)}）`);
  const failed = (d.failed_cases as { name?: string; case_id?: string }[]) ?? [];
  const tail = failed.length > 0 ? `\n失败用例：${failed.map((f) => f.name || f.case_id).join("、")}` : "";
  return `发布被门禁拦下（报告 ${String(d.report_id ?? "").slice(0, 8)}）：\n${lines.join("\n")}${tail}`;
}
