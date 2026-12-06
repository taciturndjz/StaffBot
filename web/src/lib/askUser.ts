/** sys:ask_user 的纯函数部分（与渲染分离，便于 vitest 直接测）。 */

export type AskQuestion = {
  question: string;
  options?: string[];
  multi?: boolean;
};

/** 一题一答；多题时拼成“1. 问题 → 答案”，让模型一眼看懂谁对应谁。 */
export type AskAnswers = Record<number, string>;

export function joinAnswers(questions: AskQuestion[], answers: AskAnswers): string {
  const picked = questions.map((_, i) => (answers[i] ?? "").trim());
  const filled = picked.filter((a) => a !== "");
  if (filled.length === 0) return "";
  if (questions.length === 1) return filled[0];
  return questions
    .map((q, i) => (picked[i] === "" ? "" : `${i + 1}. ${q.question} → ${picked[i]}`))
    .filter(Boolean)
    .join("\n");
}

/** 从 run 事件里取 ask_user 待办（questions 由 harness 随 run.approval.required 一起下发）。 */
export function questionsOf(data: Record<string, unknown> | undefined): AskQuestion[] {
  const raw = data?.["questions"];
  if (!Array.isArray(raw)) return [];
  const out: AskQuestion[] = [];
  for (const q of raw) {
    if (!q || typeof q !== "object") continue;
    const item = q as Record<string, unknown>;
    const text = typeof item.question === "string" ? item.question.trim() : "";
    if (!text) continue;
    const options = Array.isArray(item.options)
      ? item.options.filter((o): o is string => typeof o === "string" && o.trim() !== "")
      : undefined;
    out.push({ question: text, options, multi: item.multi === true });
  }
  return out;
}
