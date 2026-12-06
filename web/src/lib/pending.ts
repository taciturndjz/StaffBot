/** 待办选择的纯函数：一个 run 可能挂起过多次，只有 status=pending 的那条才是当前要答的。 */

export type PendingLike = {
  run_id?: string;
  task_id?: string;
  status?: string;
  created_at?: string;
  interaction_kind?: string;
  payload?: unknown;
};

/**
 * 从服务端待办列表里挑出某个 run 当前有效的那条。
 *
 * 为什么不能靠事件流：同一个 run 每轮追问都会留下一条 `run.approval.required`，
 * 已作答的旧事件永远留在里面。取错了就会一直提交旧 task_id → 后端 DUPLICATE →
 * 界面表现为「点了提交没反应」。所以只认 status=pending，且有多条时取最新。
 */
export function pickPending(list: readonly PendingLike[] | undefined, runId?: string): PendingLike | undefined {
  if (!runId || !list) return undefined;
  const live = list.filter((p) => p.run_id === runId && p.status === "pending");
  if (live.length <= 1) return live[0];
  return live.slice().sort((a, b) => (a.created_at ?? "").localeCompare(b.created_at ?? "")).pop();
}

type Ev = { seq?: number; type?: string; data?: Record<string, unknown> } | null | undefined;

/**
 * 降级路径：普通成员没有 `approval.decide` 权限，调不到服务端待办列表（403），
 * 只能用 run 自己的事件流判断「哪一条还没被答过」。
 *
 * 判据：`run.resumed` 带 task_id（作答即产生），所以「最后一个 approval.required
 * 且 task_id 不在已作答集合里」就是当前待办。这是纯函数、无权限依赖、不需要轮询。
 */
export function latestUnansweredTask(events: readonly Ev[] | undefined): PendingLike | undefined {
  const list = (events ?? []).filter((e): e is NonNullable<Ev> => Boolean(e?.type));
  const answered = new Set<string>();
  for (const e of list) {
    if (e.type !== "run.resumed") continue;
    const id = e.data?.["task_id"];
    if (typeof id === "string" && id) answered.add(id);
  }
  for (const e of list.slice().reverse()) {
    if (e.type !== "run.approval.required") continue;
    const d = e.data ?? {};
    const id = d["task_id"];
    if (typeof id !== "string" || !id || answered.has(id)) continue;
    // 事件里 questions 在顶层（pauseAskUser 的 emit 形状），表单在 payload；
    // 统一包成 payload 让调用方一个入口读题/读表单。
    const payload = d["payload"] ?? (Array.isArray(d["questions"]) ? { questions: d["questions"] } : undefined);
    return { task_id: id, interaction_kind: d["interaction_kind"] as string, payload, status: "pending" };
  }
  return undefined;
}

export type AnsweredRound = { taskID: string; questions: string[]; answer: string };

/**
 * 已作答的追问轮次（Q → A）。追问是多轮的，历史必须留在输出里，
 * 否则用户回看只剩最后一轮，前面答过的全消失。
 *
 * 配对靠 task_id：`run.approval.required` 给题目，`run.resumed` 给答案。
 */
export function answeredRounds(events: readonly Ev[] | undefined): AnsweredRound[] {
  const list = (events ?? []).filter((e): e is NonNullable<Ev> => Boolean(e?.type));
  const questions = new Map<string, string[]>();
  for (const e of list) {
    if (e.type !== "run.approval.required") continue;
    const d = e.data ?? {};
    if (d["interaction_kind"] !== "ask_user") continue;
    const id = d["task_id"];
    if (typeof id !== "string" || !id) continue;
    const qs = Array.isArray(d["questions"]) ? (d["questions"] as Array<Record<string, unknown>>) : [];
    const texts = qs.map((q) => (typeof q?.question === "string" ? q.question : "")).filter(Boolean);
    if (texts.length > 0) questions.set(id, texts);
  }
  const out: AnsweredRound[] = [];
  for (const e of list) {
    if (e.type !== "run.resumed") continue;
    const d = e.data ?? {};
    const id = d["task_id"];
    if (typeof id !== "string" || !questions.has(id)) continue;
    const raw = typeof d["decision"] === "string" ? d["decision"] : "";
    out.push({ taskID: id, questions: questions.get(id) as string[], answer: raw.replace(/^answer:/, "") });
  }
  return out;
}
