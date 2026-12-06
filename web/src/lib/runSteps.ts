/** 执行轨迹的纯函数部分：把 run events 还原成**按真实时间顺序**的一条时间线。 */

type Ev = { seq?: number; type?: string; data?: Record<string, unknown>; occurred_at_ms?: number } | null | undefined;

/** run.events 可能是 undefined（新建/未落库的 run），入口统一收口。 */
export type Events = readonly Ev[] | undefined;

export type TraceItem =
  | { kind: "think"; seq: number; text: string }
  | { kind: "tool"; seq: number; name: string; label: string; detail: string; bad?: boolean }
  | { kind: "note"; seq: number; label: string; detail: string; bad?: boolean };

export type Trace = { label: string; items: TraceItem[]; tools: number; files: number; startedAtMs: number; durationMs: number };

const NOTE_LABEL: Record<string, string> = {
  "run.approval.required": "等待人工确认",
  "run.tool.denied": "工具被拒绝",
  "run.agent.denied": "调用被策略拦截",
  "run.tool.degraded": "工具降级",
  "run.tool.fault": "工具故障",
  "run.tool.circuit_open": "熔断打开",
  "run.knowledge.restricted": "受限资料被拦截",
  "run.agent.compacted": "上下文压缩",
  "run.agent.micro_compacted": "上下文微压缩",
  "run.agent.trimmed": "上下文裁剪",
  "run.agent.truncated": "输出被截断",
  "run.agent.steered": "已插话纠偏",
  "run.agent.overflow_recovered": "溢出恢复",
};

const FILE_TOOLS = new Set(["fs.write", "fs.edit"]);

/** 工具名 → 人读标签（原始名放 title 给排查用）。 */
const TOOL_LABEL: Record<string, string> = {
  "fs.read": "读取文件",
  "fs.write": "写入文件",
  "fs.edit": "编辑文件",
  "fs.glob": "列出文件",
  "fs.grep": "搜索内容",
  "shell.exec": "执行命令",
  "knowledge.search": "知识库检索",
  "memory.remember": "记住事实",
  "memory.forget": "遗忘事实",
  todo_write: "更新计划",
  "sys:ask_user": "向你提问",
  "sys:form_input": "请填表单",
  now: "查询时间",
  tool_search: "查找工具",
  "skill.read": "读取技能",
};

function labelOf(tool: string): string {
  if (TOOL_LABEL[tool]) return TOOL_LABEL[tool];
  if (tool.startsWith("mcp:")) return "MCP 工具";
  return tool || "工具";
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

/** 4 分 16 秒 / 12 秒 —— 与 Codex 的「worked for」同一读法。 */
export function formatDuration(ms: number): string {
  const sec = Math.max(0, Math.round(ms / 1000));
  if (sec < 60) return `${sec} 秒`;
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  return s === 0 ? `${m} 分` : `${m} 分 ${s} 秒`;
}

/**
 * 时间线：连续的 reasoning 片合成一块「已思考」，工具调用/拦截各占一行，
 * 全部按 seq 交替排列 —— 这就是模型真实走过的顺序，不再拆成「思考」和「轨迹」两栏。
 */
export function buildTrace(events: Events): Trace {
  const list = (events ?? [])
    .filter((e): e is NonNullable<Ev> => Boolean(e?.type))
    .slice()
    .sort((a, b) => (a.seq ?? 0) - (b.seq ?? 0));

  const items: TraceItem[] = [];
  let tools = 0;
  let files = 0;
  let lastTool = -1;

  for (const e of list) {
    const d = e.data ?? {};
    const typ = e.type ?? "";
    if (e.type === "run.node.delta") {
      // 只有思维链进时间线；正文 delta 属于答案。
      if (d["kind"] !== "reasoning") continue;
      const piece = str(d["delta"]);
      if (!piece) continue;
      const tail = items[items.length - 1];
      if (tail && tail.kind === "think") tail.text += piece;
      else items.push({ kind: "think", seq: e.seq ?? 0, text: piece });
      continue;
    }

    if (e.type === "run.tool.call") {
      tools++;
      const name = str(d["tool"]);
      if (FILE_TOOLS.has(name)) files++;
      const brief = str(d["args_brief"]);
      const hash = str(d["args_hash"]).replace(/^sha256:/, "").slice(0, 8);
      items.push({ kind: "tool", seq: e.seq ?? 0, name, label: labelOf(name), detail: brief || hash });
      lastTool = items.length - 1;
      continue;
    }

    if (e.type === "run.tool.result") {
      // 结果挂到最近一次同名的工具行上（一行一步，不额外占位）。
      const tool = str(d["tool"]);
      for (let i = lastTool; i >= 0; i--) {
        const it = items[i];
        if (it.kind !== "tool" || it.name !== tool) continue;
        if (d["error"] === true) it.bad = true;
        break;
      }
      continue;
    }

    // 追问不是「人工确认」：按 interaction_kind 说人话，别把提问写成审批。
    let label = NOTE_LABEL[typ];
    if (typ === "run.approval.required") {
      const kind = str(d["interaction_kind"]);
      label = kind === "ask_user" ? "向你提问" : kind === "form_input" ? "请填表单" : "等待人工确认";
    }
    if (!label) continue;
    const tool = str(d["tool"]);
    items.push({
      kind: "note", seq: e.seq ?? 0, label,
      detail: tool || str(d["message"]) || str(d["error_code"]),
      bad: typ.includes("denied") || typ.includes("fault") || typ.includes("circuit"),
    });
  }

  // 时长取事件首尾时间戳（真实耗时），没有时间戳就只说步数。
  const times = list.map((e) => e.occurred_at_ms ?? 0).filter((t) => t > 0);
  const span = times.length >= 2 ? Math.max(...times) - Math.min(...times) : 0;
  const parts = [span > 0 ? `工作了 ${formatDuration(span)}` : `执行了 ${items.length} 步`];
  if (tools > 0) parts.push(`${tools} 次工具调用`);
  if (files > 0) parts.push(`改动 ${files} 个文件`);
  const startedAtMs = times.length > 0 ? Math.min(...times) : 0;
  return { label: parts.join(" · "), items, tools, files, startedAtMs, durationMs: span };
}
