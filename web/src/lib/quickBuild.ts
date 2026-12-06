/** 快速创建的多题答案收集（纯函数，便于 vitest 直接覆盖）。 */

export type QuickQuestion = {
  id?: string;
  text?: string;
  options?: string[];
  recommended?: string;
  allow_custom?: boolean;
};


export type AnswerDraft = Record<string, { picked: string; custom: string }>;

/** questionKey：优先 id，退化到题干（服务端两者之一必有）。 */
export function questionKey(q: QuickQuestion, fallbackIndex = 0): string {
  return q.id ?? q.text ?? String(fallbackIndex);
}

/** initialDraft：每题预填推荐值（什么都不改直接提交也是合法答案）。 */
export function initialDraft(questions: QuickQuestion[]): AnswerDraft {
  const out: AnswerDraft = {};
  questions.forEach((q, i) => {
    out[questionKey(q, i)] = { picked: q.recommended ?? q.options?.[0] ?? "", custom: "" };
  });
  return out;
}

/** answerOf：自定义输入优先于选项（用户手写就是明确要覆盖推荐值）。 */
export function answerOf(q: QuickQuestion, draft: AnswerDraft, fallbackIndex = 0): string {
  const d = draft[questionKey(q, fallbackIndex)] ?? { picked: "", custom: "" };
  return (d.custom || d.picked).trim();
}

/** allAnswered：本屏是否每道题都有答案（未答完时按钮置灰，而不是提交半份）。 */
export function allAnswered(questions: QuickQuestion[], draft: AnswerDraft): boolean {
  return questions.every((q, i) => answerOf(q, draft, i) !== "");
}

/**
 * collectAnswers 把当前屏的答案收成提交载荷。
 *
 * 未作答的题**跳过而不是填默认值**：编造答案会污染 Spec，也会让用户以为自己的选择被采纳了。
 */
export function collectAnswers(
  questions: QuickQuestion[],
  draft: AnswerDraft,
  previous: { question: string; answer: string }[] = [],
): { question: string; answer: string }[] {
  const batch = questions
    .map((q, i) => ({ question: q.text ?? "", answer: answerOf(q, draft, i) }))
    .filter((x) => x.answer !== "");
  return [...previous, ...batch];
}

/** dropAsked：过滤掉本轮已经问过的问题（防同一题反复出现）。 */
export function dropAsked(next: QuickQuestion[], asked: QuickQuestion[]): QuickQuestion[] {
  const seen = new Set(asked.map((q) => q.text));
  return next.filter((q) => !seen.has(q.text));
}
