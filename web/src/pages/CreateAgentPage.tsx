import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText, parseApprovalHint } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { ApprovalPromptModal, type ApprovalKind } from "../components/ApprovalPromptModal";
import { AvatarPicker } from "../components/AvatarPicker";
import { CapabilityChips } from "../components/CapabilityChips";
import { ChannelTiles } from "../components/ChannelTiles";
import { KnowledgeSourcePicker } from "../components/KnowledgeSourcePicker";
import { ModelRouteSelect } from "../components/ModelRouteSelect";
import { PermissionModeBadge, PermissionModePicker } from "../components/PermissionModePicker";
import { allAnswered, collectAnswers, dropAsked, initialDraft, questionKey } from "../lib/quickBuild";
import {
  buildAgentSpecFromQuickInput,
  normalizeSpec,
  specHighlights,
  type AgentSpec,
  type QuickQuestion,
} from "../lib/spec";
import { useSession } from "../session";
import { Avatar, isUploadedAvatar } from "../ui/avatar";
import { showAlert } from "../ui/alert";
import { Approve, Bolt, Check, ChevronDown, Plus, Send } from "../ui/icons";
import { Empty, ErrBar, Req, Spinner } from "../ui/kit";

type Channel = components["schemas"]["Channel"];
type Version = components["schemas"]["EmployeeVersion"];
type Scope = "only_me" | "team" | "all";

const SCOPES: { value: Scope; label: string; hint: string }[] = [
  { value: "only_me", label: "仅自己可用", hint: "私有助手，他人不可见" },
  { value: "team", label: "共享给团队", hint: "同团队成员可使用" },
  { value: "all", label: "全企业公开", hint: "上线到广场全员可用" },
];

const MAX_ROUNDS = 3;

/**
 * 快速创建（AgentSpec）。
 *
 * 左栏：一句话目标 + 能力胶囊 + 知识库 + AI 追问 + 交付选项。
 * 右栏：实时 AgentSpec 名片（可直接改 SOUL.md / 开场白），底部「创建并发布 / 创建并进 Studio」。
 *
 * 权威 spec 来自后端 `POST /agents/quick-build`；本地 `buildAgentSpecFromQuickInput` 只做
 * 生成前的即时预览（否则点一次「生成」之前右栏是空的）。
 */
export function CreateAgentPage({ onDone, onCancel }: { onDone: (id: string) => void; onCancel: () => void }) {
  const { session } = useSession();
  const invalidate = useInvalidate();
  const can = (key: string) => Boolean(session?.isEnterpriseAdmin || session?.keys.includes(key));
  const canCreate = can("employee.create");
  const canPublish = can("employee.publish");
  const canBind = can("employee.channel_bind");
  const canShare = can("acl.manage");

  const [name, setName] = useState("");
  const [keywords, setKeywords] = useState("");
  const [caps, setCaps] = useState<string[]>(["dynamic_plan"]);
  const [sourceIds, setSourceIds] = useState<string[]>([]);
  const [modelRoute, setModelRoute] = useState("");
  const [permissionMode, setPermissionMode] = useState("default");
  const [channels, setChannels] = useState<string[]>([]);
  const [scope, setScope] = useState<Scope>("only_me");
  const [showOptions, setShowOptions] = useState(false);

  const [questions, setQuestions] = useState<QuickQuestion[]>([]);
  const [round, setRound] = useState(0);
  const [answers, setAnswers] = useState<{ question: string; answer: string }[]>([]);
  // 多题同屏：每题的答案单独记（旧实现只有 picked/custom 一份，天然只能答一题）。
  const [draft, setDraft] = useState<Record<string, { picked: string; custom: string }>>({});
  const [generated, setGenerated] = useState<AgentSpec | null>(null);
  const [degraded, setDegraded] = useState(false);
  const [summary, setSummary] = useState("");

  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [approval, setApproval] = useState<{ kind: ApprovalKind; agentId: string; channelIDs?: string[]; permissionKey?: string; visibilityScope?: string } | null>(null);

  const routesQuery = useQuery({ queryKey: qk.modelRoutes, queryFn: async () => unwrap(await api.GET("/models/routes")) });
  const catalogQuery = useQuery({ queryKey: qk.catalog, queryFn: async () => unwrap(await api.GET("/channels/catalog")) });
  const routes = routesQuery.data ?? [];
  const channelsList: Channel[] = catalogQuery.data ?? [];

  const fail = (msg: string, title = "无法创建 Agent") => {
    setErr(msg);
    showAlert(msg, title);
  };

  // 预览用的本地 spec：用户还没点「生成」时右栏也有东西可看。
  const preview = useMemo(
    () => normalizeSpec(generated ?? buildAgentSpecFromQuickInput({
      name, keywords, capabilities: caps, sourceIds, modelRoute, permissionMode, answers,
    })),
    [generated, name, keywords, caps, sourceIds, modelRoute, permissionMode, answers],
  );
  const spec = preview;
  const h = specHighlights(spec);

  const patch = (next: Partial<AgentSpec>) => {
    setGenerated(normalizeSpec({ ...spec, ...next }));
  };

  const brief = {
    name, keywords, capabilities: caps, knowledge_source_ids: sourceIds,
    model_route: modelRoute || undefined,
    permission_mode: permissionMode as "plan" | "default" | "accept_edits" | "bypass",
    history: answers,
  };

  const askQuestions = async () => {
    setBusy("interview");
    setErr("");
    setGenerated(null);
    const res = await api.POST("/agents/quick-build", { body: { mode: "interview", ...brief } });
    setBusy("");
    if (res.error) {
      fail(errText(res.error));
      return;
    }
    const qs = res.data?.questions ?? [];
    setDegraded(Boolean(res.data?.degraded));
    setSummary(res.data?.summary ?? "");
    if (qs.length === 0) {
      await synthesize();
      return;
    }
    setQuestions(qs as QuickQuestion[]);
    setDraft(initialDraft(qs));
    setRound((r) => r + 1);
  };

  const canSubmitAll = allAnswered(questions, draft);

  /** 一次提交本屏全部答案：还有下一轮就继续，否则直接合成配置。 */
  const submitAllAnswers = async () => {
    const nextAnswers = collectAnswers(questions, draft, answers);
    if (nextAnswers.length === answers.length) return;
    setAnswers(nextAnswers);
    if (round >= MAX_ROUNDS) {
      await synthesize(nextAnswers);
      return;
    }
    setBusy("interview");
    setErr("");
    const res = await api.POST("/agents/quick-build", {
      // answers 是新形态（一次多题）；history 仍带上，兼容服务端回退路径。
      body: { mode: "interview", ...brief, answers: nextAnswers, history: nextAnswers },
    });
    setBusy("");
    if (res.error) {
      fail(errText(res.error));
      return;
    }
    const qs = dropAsked(res.data?.questions ?? [], questions) as QuickQuestion[];
    setDegraded(Boolean(res.data?.degraded));
    if (qs.length === 0 || round >= MAX_ROUNDS) {
      await synthesize(nextAnswers);
      return;
    }
    setQuestions(qs as QuickQuestion[]);
    setDraft(initialDraft(qs));
    setRound((r) => r + 1);
  };

  const synthesize = async (history = answers) => {
    setBusy("synth");
    setErr("");
    setQuestions([]);
    const res = await api.POST("/agents/quick-build", { body: { mode: "synthesize", ...brief, history } });
    setBusy("");
    if (res.error || !res.data?.spec) {
      fail(errText(res.error));
      return;
    }
    // 用户自己上传的图标不能被生成结果覆盖（模型只负责文案，不负责他上传的图）。
    const next = normalizeSpec(res.data.spec);
    if (isUploadedAvatar(spec.identity.avatar)) next.identity.avatar = spec.identity.avatar;
    setGenerated(next);
    setDegraded(Boolean(res.data.degraded));
    setSummary(res.data.summary ?? "");
  };

  const createAgent = async (): Promise<string | null> => {
    if (!spec.identity.display_name.trim()) {
      fail("请先给 Agent 起一个名称");
      return null;
    }
    setErr("");
    // 有 acl 权限时在创建请求里直接带可见范围；否则先建 only_me，再走「共享审批」（与旧流程一致）。
    // 只有持 acl.manage 才随创建带范围；否则先建 only_me，再走共享审批（后端对非 only_me 是 fail-closed）。
    const scope_ok = scope === "only_me" || canShare;
    const { data, error } = await api.POST("/agents", {
      body: {
        display_name: spec.identity.display_name,
        description: keywords,
        avatar: spec.identity.avatar,
        model_ref: spec.model.route,
        spec,
        ...(scope_ok ? { visibility_scope: scope } : {}),
      },
    });
    if (error || !data?.id) {
      fail(errText(error));
      return null;
    }
    return data.id;
  };

  const finish = async (goStudio: boolean) => {
    setBusy(goStudio ? "studio" : "publish");
    const id = await createAgent();
    if (!id) {
      setBusy("");
      return;
    }
    const notes: string[] = [];

    if (channels.length > 0) {
      if (canBind) {
        const b = await api.PUT("/agents/{id}/channels", {
          params: { path: { id } },
          body: { channel_ids: channels, trigger_rule: { require_mention: true } },
        });
        if (b.error) notes.push("渠道绑定待后续处理：" + errText(b.error));
      } else {
        await api.POST("/approvals", {
          body: { kind: "channel_bind", target_type: "employee", target_id: id, payload: { channel_ids: channels, comment: "快速创建时申请绑定渠道" } },
        });
        notes.push("已自动提交 IM 渠道绑定审批");
      }
    }

    if (scope !== "only_me" && !canShare) {
      const a = await api.PUT("/agents/{id}/access", {
        params: { path: { id } },
        body: { visibility_scope: scope, acl: [] },
      });
      if (a.error) {
        const hint = parseApprovalHint(a.error);
        if (hint) {
          await api.POST("/approvals", {
            body: { kind: "access_share", target_type: "employee", target_id: id, payload: { visibility_scope: scope, comment: "快速创建时申请共享范围" } },
          });
          notes.push("已自动提交共享范围审批");
        }
      }
    }

    if (goStudio) {
      setBusy("");
      invalidate();
      onDone(id);
      return;
    }

    const v = await api.POST("/agents/{id}/versions", { params: { path: { id } } });
    if (v.error || !v.data) {
      setBusy("");
      fail(errText(v.error));
      return;
    }
    const ver = v.data as Version;
    if (canPublish) {
      const p = await api.POST("/agents/{id}/publish", {
        params: { path: { id } },
        body: { version_id: ver.id, dsl_hash: ver.dsl_hash },
      });
      setBusy("");
      if (p.error) {
        fail(errText(p.error));
        return;
      }
      invalidate();
      onDone(id);
      return;
    }
    const ap = await api.POST("/agents/{id}/submit-approval", {
      params: { path: { id } },
      body: { comment: "通过快速创建提交上线审批" },
    });
    setBusy("");
    if (ap.error) {
      fail(errText(ap.error));
      return;
    }
    invalidate();
    if (notes.length > 0) showAlert(notes.join("，"), "已提交上线审批");
    onDone(id);
  };

  if (!canCreate) {
    return (
      <div className="list">
        <Empty
          icon={<Plus size={28} />}
          title="当前账号没有创建 Agent 权限"
          hint="普通员工默认具备 employee.create；请联系企业管理员确认你的角色。"
        />
      </div>
    );
  }

  const current = questions[0];

  return (
    <div className="stack" style={{ gap: 14 }}>
      <div className="page-head">
        <div>
          <div className="h1">创建 Agent</div>
          <div className="hint" style={{ marginTop: 2 }}>
            一句话描述目标 → 勾选所需能力 →（可选）AI 引导完善 → 生成配置并上线。
          </div>
        </div>
        <div className="page-tools">
          <button type="button" className="btn outline" onClick={onCancel}>取消</button>
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />

      <div className="quick-grid">
        <div className="stack">
          <div className="card">
            <div className="card-h"><b>1. 它是谁、帮什么忙</b><span className="right hint">用日常语言描述即可</span></div>
            <div className="card-b">
              <div className="editor">
                <label>Agent 名称 <Req /></label>
                <input className="inp" value={name} autoFocus onChange={(e) => { setName(e.target.value); setGenerated(null); }}
                  placeholder="例如：值班运维助手" />

                <label>一句话目标 / 关键词</label>
                <textarea className="inp" rows={3} value={keywords}
                  onChange={(e) => { setKeywords(e.target.value); setGenerated(null); }}
                  placeholder={"例如：帮研发一组查运维手册和差旅制度，记住我的汇报偏好，高危操作先问我。\n描述越具体，生成的角色设定与工作准则越准确。"} />

                <label>图标</label>
                <AvatarPicker value={spec.identity.avatar} name={spec.identity.display_name} disabled={busy !== ""}
                  onChange={(v) => patch({ identity: { ...spec.identity, avatar: v } })} />
              </div>
            </div>
          </div>

          <div className="card">
            <div className="card-h">
              <b>2. 需要哪些能力</b>
              <span className="right hint">悬停查看能力说明；置灰项为即将开放能力</span>
            </div>
            <div className="card-b">
              <CapabilityChips value={caps} onChange={(ids) => { setCaps(ids); setGenerated(null); }} disabled={busy !== ""} />
            </div>
          </div>

          {caps.includes("knowledge_rag") && (
            <div className="card">
              <div className="card-h"><b>3. 挂哪些资料</b><span className="right hint">检索自动按提问人权限过滤；更新资料无需重新发布 Agent</span></div>
              <div className="card-b">
                <KnowledgeSourcePicker value={sourceIds} onChange={(ids) => { setSourceIds(ids); setGenerated(null); }} disabled={busy !== ""} />
              </div>
            </div>
          )}

          <div className="card">
            <div className="card-h">
              <b>{caps.includes("knowledge_rag") ? "4" : "3"}. AI 追问完善 <span className="tag">可选</span></b>
              <span className="right hint">
                {degraded ? "当前使用内置模板快速生成配置" : `最多 ${MAX_ROUNDS} 轮，随时可跳过`}
              </span>
            </div>
            <div className="card-b">
              {current ? (
                <div className="stack" style={{ gap: 10 }}>
                  <div className="bar">
                    <span className="tag">第 {round} / {MAX_ROUNDS} 轮 · {questions.length} 题</span>
                    <span className="hint">一次答完这几题，再一起提交</span>
                  </div>
                  {questions.map((q, qi) => {
                    const key = questionKey(q, qi);
                    const d = draft[key] ?? { picked: "", custom: "" };
                    return (
                      <div className="stack" key={key} style={{ gap: 6, paddingTop: qi > 0 ? 8 : 0,
                        borderTop: qi > 0 ? "1px solid var(--line)" : undefined }}>
                        <b style={{ fontSize: 13.5 }}>{qi + 1}. {q.text}</b>
                        <div className="pill-row">
                          {(q.options ?? []).map((opt) => (
                            <button key={opt} type="button" className={"tag" + (d.picked === opt && !d.custom ? " on" : "")}
                              onClick={() => setDraft((prev) => ({ ...prev, [key]: { picked: opt, custom: "" } }))}>
                              {d.picked === opt && !d.custom ? <Check size={11} /> : null}{opt}
                              {opt === q.recommended ? <span className="hint">推荐</span> : null}
                            </button>
                          ))}
                        </div>
                        {q.allow_custom !== false && (
                          <input className="inp" value={d.custom}
                            onChange={(e) => setDraft((prev) => ({ ...prev, [key]: { picked: "", custom: e.target.value } }))}
                            placeholder="也可以直接写你的答案…" />
                        )}
                      </div>
                    );
                  })}
                  <div className="bar">
                    <button type="button" className="btn primary sm" disabled={busy !== "" || !canSubmitAll}
                      title={canSubmitAll ? "" : "请先答完本屏全部题目"}
                      onClick={() => void submitAllAnswers()}>
                      {busy === "interview" ? <Spinner /> : <Send size={12} />}
                      {round >= MAX_ROUNDS ? "提交并生成配置" : "提交并继续"}
                    </button>
                    <button type="button" className="btn outline sm" disabled={busy !== ""} onClick={() => void synthesize()}>
                      跳过追问，直接生成配置
                    </button>
                  </div>
                </div>
              ) : (
                <div className="stack" style={{ gap: 8 }}>
                  <div className="bar">
                    <button type="button" className="btn primary sm" disabled={busy !== "" || !keywords.trim()}
                      onClick={() => void askQuestions()}>
                      {busy === "interview" ? <Spinner /> : <Bolt size={13} />}AI 引导完善（推荐）
                    </button>
                    <button type="button" className="btn outline sm" disabled={busy !== "" || !keywords.trim()}
                      onClick={() => void synthesize()}>
                      {busy === "synth" ? <Spinner /> : <Check size={13} />}跳过追问，直接生成配置
                    </button>
                    <span className="hint">生成后可在右侧直接修改角色设定与开场白</span>
                  </div>
                  {summary && <div className="hint">{summary}</div>}
                </div>
              )}
            </div>
          </div>

          <div className="card">
            <div className="card-h clamp-head" role="button" tabIndex={0} aria-expanded={showOptions}
              onClick={() => setShowOptions((v) => !v)}
              onKeyDown={(e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); setShowOptions((v) => !v); } }}>
              <b>{caps.includes("knowledge_rag") ? "5" : "4"}. 交付选项 <span className="tag">可留默认</span></b>
              <span className="right bar" style={{ gap: 10 }}>
                <span className="hint">
                  {routes.find((r) => r.route_ref === spec.model.route)?.display_name ?? "默认模型"} · {SCOPES.find((s) => s.value === scope)?.label} · {channels.length} 个渠道
                </span>
                <span className={"clamp-chev" + (showOptions ? " open" : "")} aria-hidden><ChevronDown size={13} /></span>
              </span>
            </div>
            {showOptions && (
              <div className="card-b">
                <div className="editor">
                  <label>模型路由</label>
                  <ModelRouteSelect value={spec.model.route ?? ""} routes={routes}
                    onChange={(ref) => { setModelRoute(ref); patch({ model: { ...spec.model, route: ref } }); }}
                    onSaved={() => void routesQuery.refetch()} />

                  <label>权限模式 <span className="hint">执行关键操作前是否需人工确认</span></label>
                  <PermissionModePicker value={(spec.guardrails?.default_permission_mode ?? "default")}
                    onChange={(m) => {
                      setPermissionMode(m);
                      patch({ guardrails: { ...spec.guardrails, default_permission_mode: m } });
                    }} />

                  <label>可用范围</label>
                  <div className="pill-row">
                    {SCOPES.map((sc) => (
                      <button key={sc.value} type="button" className={"tile" + (scope === sc.value ? " on" : "")}
                        style={{ flex: "1 1 120px", height: "auto", padding: "8px 11px", flexDirection: "column", alignItems: "flex-start", gap: 2 }}
                        onClick={() => setScope(sc.value)}>
                        <b style={{ fontSize: 13 }}>{sc.label}</b>
                        <span className="hint" style={{ fontSize: 12 }}>{sc.hint}</span>
                      </button>
                    ))}
                  </div>

                  <label>IM 渠道</label>
                  <ChannelTiles channels={channelsList} picked={channels} onChange={setChannels} />
                </div>
              </div>
            )}
          </div>
        </div>

        <aside className="quick-preview">
          <div className="card">
            <div className="card-h"><b>Agent 配置预览</b><span className="right tag">实时同步</span></div>
            <div className="card-b" style={{ gap: 12 }}>
              <div className="bar" style={{ gap: 10 }}>
                <Avatar name={spec.identity.display_name || "助手"} avatarURL={spec.identity.avatar} size={38} />
                <div style={{ minWidth: 0 }}>
                  <div style={{ fontWeight: 600, fontSize: 14.5 }}>{spec.identity.display_name || "未命名 Agent"}</div>
                  <div className="hint">{keywords.trim() || "填写一句话目标后展示摘要"}</div>
                </div>
              </div>

              <div className="pg-bubble bot" style={{ width: "100%" }}>
                <div style={{ fontSize: 13, lineHeight: 1.6 }}>
                  {spec.identity.opening_statement || "你好！我是你的新助手。"}
                </div>
                {(spec.identity.suggested_questions ?? []).length > 0 && (
                  <div className="pg-suggests" style={{ marginTop: 8 }}>
                    {(spec.identity.suggested_questions ?? []).slice(0, 3).map((q, i) => (
                      <span key={i} className="pg-suggest" style={{ cursor: "default" }}>{q}</span>
                    ))}
                  </div>
                )}
              </div>

              <div className="stack" style={{ gap: 6 }}>
                <div className="kv"><span>能力</span><b>{caps.length > 0 ? `${caps.length} 项已开` : "基础对话"}</b></div>
                <div className="kv"><span>知识库</span><b>{h.sourceCount > 0 ? `${h.sourceCount} 篇 · 混合检索${h.hybrid ? "已开" : ""}` : "未接入"}</b></div>
                <div className="kv"><span>长期记忆</span><b>{h.longTerm ? "已开启（仅私聊）" : "未开启"}</b></div>
                <div className="kv"><span>工具</span><b>{h.toolCount} 个（含规划与追问）</b></div>
                <div className="kv"><span>权限模式</span><b><PermissionModeBadge value={h.mode} /></b></div>
                <div className="kv"><span>预算</span><b>单轮最多 {h.steps} 步 · 6.4 万字上下文</b></div>
              </div>

              <div className="divider" />
              <div className="editor">
                <label>角色设定与准则</label>
                <textarea className="inp" rows={6} value={spec.identity.soul_md ?? ""} spellCheck={false}
                  onChange={(e) => patch({ identity: { ...spec.identity, soul_md: e.target.value } })} />
                <label>开场白</label>
                <input className="inp" value={spec.identity.opening_statement ?? ""}
                  onChange={(e) => patch({ identity: { ...spec.identity, opening_statement: e.target.value } })} />
              </div>
            </div>
            <div className="quick-actions">
              <button type="button" className="btn primary" disabled={busy !== "" || !spec.identity.display_name.trim()}
                onClick={() => void finish(false)}>
                {busy === "publish" ? <Spinner /> : <Approve size={14} />}
                {canPublish ? "创建并发布上线" : "创建并提交上线审批"}
              </button>
              <button type="button" className="btn outline" disabled={busy !== ""} onClick={() => void finish(true)}>
                {busy === "studio" ? <Spinner /> : <Bolt size={13} />}创建并进入详细配置
              </button>
            </div>
          </div>

          <div className="hint" style={{ padding: "0 4px" }}>
            创建后仍可随时调整模型、记忆、知识库与安全策略，修改后直接保存即可生效。
          </div>
        </aside>
      </div>

      {approval && (
        <ApprovalPromptModal
          kind={approval.kind}
          agentID={approval.agentId}
          channelIDs={approval.channelIDs}
          visibilityScope={approval.visibilityScope}
          onClose={() => setApproval(null)}
          onDone={() => { setApproval(null); invalidate(); }}
        />
      )}
    </div>
  );
}
