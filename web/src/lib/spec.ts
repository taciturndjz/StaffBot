import type { components } from "../api/schema";

export type AgentSpec = components["schemas"]["AgentSpec"];
export type CapabilityChip = components["schemas"]["CapabilityChip"];
export type QuickQuestion = components["schemas"]["QuickQuestion"];

/** 快速创建时前端能填的全部输入（不含 AI 追问历史）。 */
export type QuickInput = {
  name: string;
  keywords: string;
  capabilities: string[];
  sourceIds: string[];
  modelRoute: string;
  permissionMode: string;
  answers?: { question: string; answer: string }[];
};

/**
 * 能力 id → AgentSpec 字段的**本地预览**映射。
 * 权威合并在后端（`services/control-plane/app/quick_build.go`）：这里只负责在用户点「生成」之前
 * 让右栏名片有东西可看，服务端返回后一律以服务端结果为准。
 */
const CAP_TOOLS: Record<string, string[]> = {
  dynamic_plan: ["todo_write", "sys:ask_user"],
  knowledge_rag: ["knowledge.search"],
  user_memory: ["memory.remember", "memory.forget"],
};

export function toolsFor(capabilities: string[]): string[] {
  const out = new Set<string>(CAP_TOOLS.dynamic_plan);
  for (const c of capabilities) for (const t of CAP_TOOLS[c] ?? []) out.add(t);
  return [...out];
}

/** 保底合法的最小草稿：名称/关键词为空时也能渲染预览，不至于白屏。 */
export function buildAgentSpecFromQuickInput(input: QuickInput): AgentSpec {
  const name = (input.name || input.keywords || "新 Agent").trim().slice(0, 24) || "新 Agent";
  const goal = (input.keywords || "帮助同事完成日常问答与资料查询").trim();
  const has = (id: string) => input.capabilities.includes(id);
  const mode = (["plan", "default", "accept_edits", "bypass"] as const).find((m) => m === input.permissionMode) ?? "default";
  const soul = [
    `# 角色`,
    `你是「${name}」。${goal}`,
    ``,
    `# 工作准则`,
    `- 结论先行，再给依据；没有依据时直接说「资料中没有」，不要编造。`,
    `- 多步任务先制定分步计划，并在执行过程中逐步更新进度。`,
    ...(has("knowledge_rag") ? [`- 先检索知识库再回答，并标注来源标题。`] : []),
    ...(has("user_memory") ? [`- 用户提到稳定偏好时自动记住（仅限私聊）。`] : []),
    ...(input.answers ?? []).filter((a) => a.answer.trim()).map((a) => `- 用户补充（${a.question}）：${a.answer}`),
  ].join("\n");

  return {
    identity: {
      display_name: name,
      avatar: "preset:indigo",
      soul_md: soul,
      opening_statement: `你好，我是「${name}」。有什么需要我帮忙的？`,
      suggested_questions: ["你能做什么？", "帮我查一下相关制度"],
    },
    model: { route: input.modelRoute || "route:default-chat", temperature: 0.2, top_p: 0.9, max_output_tokens: 2048 },
    memory: {
      enabled: true,
      window_turns: 6,
      auto_compact: true,
      compact_threshold_tokens: 24000,
      long_term_enabled: has("user_memory"),
    },
    knowledge: has("knowledge_rag")
      ? { source_ids: input.sourceIds, top_k: 5, hybrid_enabled: true }
      : { source_ids: [], top_k: 5 },
    tools: { builtin: toolsFor(input.capabilities), deferred_threshold: 20 },
    guardrails: {
      // human_approval 只追加审批规则，不覆盖用户选的模式（模式是个人偏好，不是能力的副作用）。
      default_permission_mode: mode,
      approval_rules: has("human_approval") ? [{ tool_pattern: "*", action: "require_approval" }] : [],
      budget: { max_steps: 12, max_tokens: 64000, max_elapsed_ms: 180000 },
    },
  };
}

/** 补全后的规格：编辑器/预览可以不做 undefined 判断（少一层 `?.` 噪音）。 */
export type NormalizedSpec = AgentSpec & {
  identity: NonNullable<AgentSpec["identity"]>;
  model: NonNullable<AgentSpec["model"]>;
  memory: NonNullable<AgentSpec["memory"]>;
  knowledge: NonNullable<AgentSpec["knowledge"]>;
  tools: NonNullable<AgentSpec["tools"]>;
  guardrails: NonNullable<AgentSpec["guardrails"]> & { budget: NonNullable<NonNullable<AgentSpec["guardrails"]>["budget"]> };
};

/** 后端返回的 AgentSpec 可能省略可选字段；预览/编辑器统一用这个补全。 */
export function normalizeSpec(spec: AgentSpec): NormalizedSpec {
  return {
    ...spec,
    identity: { suggested_questions: [], soul_md: "", ...spec.identity },
    model: { route: "route:default-chat", temperature: 0.2, top_p: 0.9, max_output_tokens: 2048, ...spec.model },
    memory: { enabled: true, window_turns: 6, auto_compact: true, compact_threshold_tokens: 24000, long_term_enabled: false, ...spec.memory },
    knowledge: { source_ids: [], top_k: 5, hybrid_enabled: true, ...spec.knowledge },
    tools: { builtin: ["todo_write", "sys:ask_user"], deferred_threshold: 20, ...spec.tools },
    guardrails: {
      default_permission_mode: "default",
      approval_rules: [],
      budget: { max_steps: 12, max_tokens: 64000, max_elapsed_ms: 180000 },
      hooks: [],
      ...spec.guardrails,
    },
  };
}

/** 从 Employee.dsl 里取 AgentSpec。唯一文档类型：不是对象就当空草稿（合法 JSON 已由后端校验）。 */
export function specFromDsl(dsl: unknown): NormalizedSpec | null {
  if (!dsl || typeof dsl !== "object") return null;
  return normalizeSpec(dsl as AgentSpec);
}

/** 右栏名片用的三行摘要（纯展示，不参与保存）。 */
export function specHighlights(spec: AgentSpec) {
  const tools = spec.tools?.builtin ?? [];
  return {
    toolCount: tools.length,
    sourceCount: spec.knowledge?.source_ids?.length ?? 0,
    longTerm: Boolean(spec.memory?.long_term_enabled),
    hybrid: Boolean(spec.knowledge?.hybrid_enabled),
    mode: spec.guardrails?.default_permission_mode ?? "default",
    steps: spec.guardrails?.budget?.max_steps ?? 0,
  };
}
