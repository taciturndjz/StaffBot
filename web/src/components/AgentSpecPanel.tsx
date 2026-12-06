import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api/client";
import { qk, unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { normalizeSpec, type AgentSpec } from "../lib/spec";
import { Bolt, Check, Doc, Ledger, Plug, Plus, Shield, Trash } from "../ui/icons";
import { Req, Switch } from "../ui/kit";
import { AvatarPicker } from "./AvatarPicker";
import { KnowledgeSourcePicker } from "./KnowledgeSourcePicker";
import { ModelRouteSelect } from "./ModelRouteSelect";
import { PermissionModePicker } from "./PermissionModePicker";

type ModelRoute = components["schemas"]["ModelRoute"];

/** 可勾选的内置工具：与后端 quick_build 暴露的集合一致。 */
const TOOLS: { id: string; label: string; desc: string }[] = [
  { id: "todo_write", label: "动态任务规划", desc: "多步任务先制定分步计划，执行中实时更新进度" },
  { id: "sys:ask_user", label: "主动追问澄清", desc: "信息不足时向用户提问（渲染为选项卡片）" },
  { id: "knowledge.search", label: "企业知识库检索", desc: "按需改写查询并检索知识库（需先挂载知识源）" },
  { id: "memory.remember", label: "长期偏好记忆", desc: "将用户的稳定偏好写入长期记忆（仅私聊生效）" },
  { id: "memory.forget", label: "历史记忆清理", desc: "删除不再适用的历史偏好记忆" },
  { id: "now", label: "实时时间查询", desc: "读取标准时间，避免回答中编造日期" },
  // 沙箱工具（capability-hub 未部署时后端不暴露，勾了也不会有假开关）。
  { id: "fs.read", label: "读取工作区文件", desc: "带行号读文本文件，大文件分页（只读）" },
  { id: "fs.glob", label: "列出工作区文件", desc: "按 glob 匹配、按修改时间倒序（只读）" },
  { id: "fs.grep", label: "搜索工作区内容", desc: "正则搜索文件内容，返回 文件:行号:文本（只读）" },
  { id: "fs.write", label: "写入工作区文件", desc: "原子写入（写操作，受权限模式与审批规则约束）" },
  { id: "fs.edit", label: "精确改写文件", desc: "按唯一锚点替换（改操作，锚点不唯一会拒绝）" },
  { id: "shell.exec", label: "执行命令", desc: "沙箱内跑命令（断网/只读根，30s 默认超时）" },
];

/**
 * AgentSpec 装配面板（Agent 的原生编辑视图）。
 *
 * 只编辑「人真正要改的东西」：身份/SOUL、模型与记忆、知识库、工具与护栏。
 * 保存走 `PUT /agents/{id}/dsl`（提交 AgentSpec），**绝不**调 `/basic`（那会把规格编译成 DAG 并覆盖）。
 */
export function AgentSpecPanel({
  spec: raw, routes, disabled, onChange,
}: {
  spec: AgentSpec;
  routes: ModelRoute[];
  disabled?: boolean;
  onChange: (next: AgentSpec) => void;
}) {
  const spec = normalizeSpec(raw);
  const [suggest, setSuggest] = useState("");
  // 技能列表来自控制面（读接口全员可用）；未接 capability-hub 时返回空数组，前端据此显示引导文案。
  const skillsQuery = useQuery({
    queryKey: qk.skills,
    queryFn: async () => unwrap(await api.GET("/skills")),
  });
  const skills = skillsQuery.data?.skills ?? [];
  // MCP 目录：读接口全员可用；没接 capability-hub 时后端返回空数组（不显示假开关）。
  const mcpQuery = useQuery({
    queryKey: qk.mcpServers,
    queryFn: async () => unwrap(await api.GET("/admin/mcp-servers")),
  });
  const mcpServers = (mcpQuery.data?.servers ?? []).filter((s) => s.enabled !== false);

  const patch = (next: Partial<AgentSpec>) => onChange(normalizeSpec({ ...spec, ...next }));
  const setMem = (next: Partial<NonNullable<AgentSpec["memory"]>>) => patch({ memory: { ...spec.memory, ...next } });
  const setKnow = (next: Partial<NonNullable<AgentSpec["knowledge"]>>) => patch({ knowledge: { ...spec.knowledge, ...next } });
  const setGuard = (next: Partial<NonNullable<AgentSpec["guardrails"]>>) => patch({ guardrails: { ...spec.guardrails, ...next } });
  const tools = spec.tools.builtin ?? [];
  const toggleTool = (id: string) =>
    patch({ tools: { ...spec.tools, builtin: tools.includes(id) ? tools.filter((t) => t !== id) : [...tools, id] } });

  return (
    <div className="stack">
      <div className="card">
        <div className="card-h"><b>身份与角色设定</b><span className="right hint">决定它在广场与 IM 里的形象和行为准则</span></div>
        <div className="card-b">
          <div className="editor">
            <label>展示名称 <Req /></label>
            <input className="inp" disabled={disabled} value={spec.identity.display_name}
              onChange={(e) => patch({ identity: { ...spec.identity, display_name: e.target.value } })} />
            <label>图标</label>
            <AvatarPicker value={spec.identity.avatar} name={spec.identity.display_name} disabled={disabled}
              onChange={(v) => patch({ identity: { ...spec.identity, avatar: v } })} />
            <label>角色设定与工作准则</label>
            <textarea className="inp" rows={9} disabled={disabled} spellCheck={false} value={spec.identity.soul_md ?? ""}
              onChange={(e) => patch({ identity: { ...spec.identity, soul_md: e.target.value } })} />
            <label>开场白</label>
            <textarea className="inp" rows={2} disabled={disabled} value={spec.identity.opening_statement ?? ""}
              onChange={(e) => patch({ identity: { ...spec.identity, opening_statement: e.target.value } })} />
            <label>推荐引导提问</label>
            <div className="bar">
              <input className="inp" disabled={disabled} value={suggest} onChange={(e) => setSuggest(e.target.value)}
                placeholder="输入示例问题按 Enter 添加（最多 5 条）"
                onKeyDown={(e) => {
                  if (e.key !== "Enter" || !suggest.trim()) return;
                  e.preventDefault();
                  const qs = spec.identity.suggested_questions ?? [];
                  if (qs.length >= 5) return;
                  patch({ identity: { ...spec.identity, suggested_questions: [...qs, suggest.trim()] } });
                  setSuggest("");
                }} />
              <button type="button" className="btn sm outline" disabled={disabled || !suggest.trim() || (spec.identity.suggested_questions ?? []).length >= 5}
                onClick={() => {
                  const qs = spec.identity.suggested_questions ?? [];
                  patch({ identity: { ...spec.identity, suggested_questions: [...qs, suggest.trim()] } });
                  setSuggest("");
                }}><Plus size={12} />添加</button>
            </div>
            {(spec.identity.suggested_questions ?? []).length > 0 && (
              <div className="pill-row">
                {(spec.identity.suggested_questions ?? []).map((q, i) => (
                  <span key={`${q}-${i}`} className="tag">
                    {q}
                    <button type="button" className="more" style={{ width: 16, height: 16 }} disabled={disabled}
                      onClick={() => patch({ identity: { ...spec.identity, suggested_questions: (spec.identity.suggested_questions ?? []).filter((_, j) => j !== i) } })}>×</button>
                  </span>
                ))}
              </div>
            )}
          </div>
        </div>
      </div>

      <div className="card">
        <div className="card-h"><b>模型与双层记忆</b><span className="right hint">所有调用经控制面网关；记忆严格按人隔离</span></div>
        <div className="card-b">
          <div className="editor">
            <label>模型路由</label>
            <ModelRouteSelect value={spec.model.route ?? ""} routes={routes} compact
              onChange={(ref) => patch({ model: { ...spec.model, route: ref } })} />
            <label>温度 / Top-P / 输出上限</label>
            <div className="var-row" style={{ gridTemplateColumns: "1fr 1fr 1fr" }}>
              <input type="number" className="inp" disabled={disabled} min={0} max={2} step={0.1}
                value={spec.model.temperature ?? 0.2}
                onChange={(e) => patch({ model: { ...spec.model, temperature: Number(e.target.value) } })} />
              <input type="number" className="inp" disabled={disabled} min={0.1} max={1} step={0.05}
                value={spec.model.top_p ?? 0.9}
                onChange={(e) => patch({ model: { ...spec.model, top_p: Number(e.target.value) } })} />
              <input type="number" className="inp" disabled={disabled} min={128} max={32768} step={256}
                value={spec.model.max_output_tokens ?? 2048}
                onChange={(e) => patch({ model: { ...spec.model, max_output_tokens: Number(e.target.value) } })} />
            </div>

            <label>会话记忆</label>
            <div className="bar">
              <Switch on={spec.memory.enabled ?? true} onToggle={() => setMem({ enabled: !spec.memory.enabled })} label="多轮上下文记忆" />
              <Switch on={spec.memory.auto_compact ?? true} onToggle={() => setMem({ auto_compact: !spec.memory.auto_compact })} label="超预算自动压缩" />
            </div>
            <div className="bar">
              <span className="hint">滑动窗口</span>
              <input type="number" className="inp" style={{ maxWidth: 90 }} min={1} max={30} disabled={disabled}
                value={spec.memory.window_turns ?? 6} onChange={(e) => setMem({ window_turns: Number(e.target.value) })} />
              <span className="hint">压缩阈值（估算 token，默认 24000）</span>
              <input type="number" className="inp" style={{ maxWidth: 120 }} min={1000} max={200000} step={1000} disabled={disabled}
                value={spec.memory.compact_threshold_tokens ?? 24000}
                onChange={(e) => setMem({ compact_threshold_tokens: Number(e.target.value) })} />
            </div>

            <label>长期用户记忆</label>
            <div className="bar">
              <Switch on={spec.memory.long_term_enabled ?? false}
                onToggle={() => setMem({ long_term_enabled: !spec.memory.long_term_enabled })}
                label="跨会话记住「我」的稳定偏好（仅私聊，群聊不读不写）" />
            </div>
          </div>
        </div>
      </div>

      <div className="card">
        <div className="card-h"><b>知识库与混合检索</b><span className="right hint">检索自动按提问人权限过滤；群聊仅使用团队共享资料</span></div>
        <div className="card-b">
          <div className="bar" style={{ marginBottom: 8 }}>
            <Switch on={spec.knowledge.hybrid_enabled ?? true} onToggle={() => setKnow({ hybrid_enabled: !spec.knowledge.hybrid_enabled })}
              label="关键词 + 语义向量混合检索" />
            <span className="hint">取回条数</span>
            <input type="number" className="inp" style={{ maxWidth: 80 }} min={1} max={20} disabled={disabled}
              value={spec.knowledge.top_k ?? 5} onChange={(e) => setKnow({ top_k: Number(e.target.value) })} />
          </div>
          <KnowledgeSourcePicker value={spec.knowledge.source_ids ?? []}
            onChange={(ids) => setKnow({ source_ids: ids })} disabled={disabled} />
        </div>
      </div>

      <div className="card">
        <div className="card-h"><b>工具与安全策略</b><span className="right hint">运行期按权限模式与审批规则自动拦截高危操作</span></div>
        <div className="card-b">
          <label className="hint" style={{ display: "block", marginBottom: 6 }}>
            内置工具（勾选即启用；知识检索需先挂载知识源，长期偏好记忆需先开启长期记忆）
          </label>
          <div className="spec-grid">
            {TOOLS.map((t) => {
              const on = tools.includes(t.id);
              const blocked = (t.id === "knowledge.search" && (spec.knowledge.source_ids ?? []).length === 0) ||
                (t.id.startsWith("memory.") && !spec.memory.long_term_enabled);
              return (
                <button key={t.id} type="button" disabled={disabled || blocked}
                  className={"cap-chip" + (on ? " on" : "")} style={{ opacity: blocked ? 0.5 : 1 }}
                  onClick={() => toggleTool(t.id)} title={blocked ? "先挂知识源 / 开启长期记忆" : t.desc}>
                  <span className="cap-ic">{t.id.startsWith("memory.") ? <Ledger size={14} /> : t.id === "knowledge.search" ? <Doc size={14} /> : t.id === "sys:ask_user" ? <Shield size={14} /> : <Bolt size={14} />}</span>
                  <span className="cap-txt"><b>{t.label}</b><small>{t.desc}</small></span>
                  {on ? <span className="cap-on"><Check size={12} /></span> : null}
                </button>
              );
            })}
          </div>

          <label style={{ display: "block", marginTop: 10, marginBottom: 6 }}>
            工具按需加载阈值
          </label>
          <div className="bar">
            <input type="number" className="inp" style={{ maxWidth: 100 }} min={1} max={60} disabled={disabled}
              value={spec.tools.deferred_threshold ?? 12}
              onChange={(e) => patch({ tools: { ...spec.tools, deferred_threshold: Number(e.target.value) || 12 } })} />
            <span className="hint">
              可延迟工具超过 {spec.tools.deferred_threshold ?? 12} 个时，首轮只给核心工具 +
              tool_search，模型按需搜索加载（省上下文，代价是多一次往返）
            </span>
          </div>

          <label style={{ display: "block", marginTop: 10, marginBottom: 6 }}>技能（SOP 按需读取）</label>
          {skills.length === 0 ? (
            <div className="hint">当前租户还没有技能。技能是「什么时候该怎么做」的规范文档，模型会按需读取正文。</div>
          ) : (
            <div className="spec-grid">
              {skills.map((sk) => {
                const picked = (spec.skills ?? []).some((x) => x.name === sk.name);
                return (
                  <button key={sk.name} type="button" disabled={disabled}
                    className={"cap-chip" + (picked ? " on" : "")}
                    onClick={() => {
                      const cur = spec.skills ?? [];
                      patch({ skills: picked ? cur.filter((x) => x.name !== sk.name) : [...cur, { name: sk.name }] });
                    }}
                    title={sk.description}>
                    <span className="cap-ic"><Doc size={14} /></span>
                    <span className="cap-txt"><b>{sk.name}</b><small>{sk.description}</small></span>
                    {picked ? <span className="cap-on"><Check size={12} /></span> : null}
                  </button>
                );
              })}
            </div>
          )}

          <label style={{ display: "block", marginTop: 10, marginBottom: 6 }}>外部工具（MCP）</label>
          {mcpServers.length === 0 ? (
            <div className="hint">
              当前没有可用的 MCP Server。接入企业系统后，这里的工具会按需加载（不会一次灌满上下文）。
            </div>
          ) : (
            <div className="spec-grid">
              {mcpServers.map((srv) => {
                const picked = (spec.tools.mcp_servers ?? []).includes(srv.name ?? "");
                return (
                  <button key={srv.name} type="button" disabled={disabled}
                    className={"cap-chip" + (picked ? " on" : "")}
                    onClick={() => {
                      const cur = spec.tools.mcp_servers ?? [];
                      patch({
                        tools: {
                          ...spec.tools,
                          mcp_servers: picked ? cur.filter((n) => n !== srv.name) : [...cur, srv.name ?? ""],
                        },
                      });
                    }}
                    title={srv.endpoint_url}>
                    <span className="cap-ic"><Plug size={14} /></span>
                    <span className="cap-txt">
                      <b>{srv.name}</b>
                      <small>{srv.auth_mode === "obo" ? "以提问人身份调用" : "服务账号调用"}</small>
                    </span>
                    {picked ? <span className="cap-on"><Check size={12} /></span> : null}
                  </button>
                );
              })}
            </div>
          )}

          <label style={{ display: "block", marginTop: 10, marginBottom: 6 }}>权限模式</label>
          <PermissionModePicker value={(spec.guardrails.default_permission_mode ?? "default")}
            onChange={(m) => setGuard({ default_permission_mode: m })} />

          <label style={{ display: "block", marginTop: 10, marginBottom: 6 }}>工具审批规则（支持按工具名称或 `*` 通配匹配）</label>
          <div className="stack" style={{ gap: 6 }}>
            {(spec.guardrails.approval_rules ?? []).map((r, i) => (
              <div key={i} className="var-row" style={{ gridTemplateColumns: "1fr 160px 32px" }}>
                <input className="inp mono" disabled={disabled} value={r.tool_pattern ?? ""}
                  placeholder="* 或 knowledge.search"
                  onChange={(e) => setGuard({ approval_rules: (spec.guardrails.approval_rules ?? []).map((x, j) => j === i ? { ...x, tool_pattern: e.target.value } : x) })} />
                <select className="inp" disabled={disabled} value={r.action ?? "require_approval"}
                  onChange={(e) => setGuard({ approval_rules: (spec.guardrails.approval_rules ?? []).map((x, j) => j === i ? { ...x, action: e.target.value as "allow" | "deny" | "require_approval" } : x) })}>
                  <option value="require_approval">需要审批</option>
                  <option value="allow">直接放行</option>
                  <option value="deny">禁止</option>
                </select>
                <button type="button" className="more" disabled={disabled}
                  onClick={() => setGuard({ approval_rules: (spec.guardrails.approval_rules ?? []).filter((_, j) => j !== i) })}>
                  <Trash size={13} />
                </button>
              </div>
            ))}
            <div className="bar">
              <button type="button" className="btn sm outline" disabled={disabled}
                onClick={() => setGuard({ approval_rules: [...(spec.guardrails.approval_rules ?? []), { tool_pattern: "*", action: "require_approval" }] })}>
                <Plus size={12} />添加规则
              </button>
              <span className="hint">只读工具（检索/时间/计划）不受规则影响，永远放行</span>
            </div>
          </div>

          <label style={{ display: "block", marginTop: 10, marginBottom: 6 }}>预算（超限直接失败，不会无限重试）</label>
          <div className="var-row" style={{ gridTemplateColumns: "1fr 1fr 1fr" }}>
            <div className="field-stack">
              <label>最大步数</label>
              <input type="number" className="inp" min={1} max={50} disabled={disabled}
                value={spec.guardrails.budget.max_steps ?? 12}
                onChange={(e) => setGuard({ budget: { ...spec.guardrails.budget, max_steps: Number(e.target.value) } })} />
            </div>
            <div className="field-stack">
              <label>最大 token</label>
              <input type="number" className="inp" min={1000} max={200000} step={1000} disabled={disabled}
                value={spec.guardrails.budget.max_tokens ?? 64000}
                onChange={(e) => setGuard({ budget: { ...spec.guardrails.budget, max_tokens: Number(e.target.value) } })} />
            </div>
            <div className="field-stack">
              <label>最大耗时 (ms)</label>
              <input type="number" className="inp" min={5000} max={600000} step={5000} disabled={disabled}
                value={spec.guardrails.budget.max_elapsed_ms ?? 180000}
                onChange={(e) => setGuard({ budget: { ...spec.guardrails.budget, max_elapsed_ms: Number(e.target.value) } })} />
            </div>
          </div>
        </div>
      </div>

      <div className="card">
        <div className="card-h"><b>配置结构预览（只读）</b><span className="right hint">保存时提交的完整配置内容</span></div>
        <div className="card-b">
          <textarea className="spec-json" readOnly rows={14} spellCheck={false} value={JSON.stringify(spec, null, 2)} />
        </div>
      </div>
    </div>
  );
}
