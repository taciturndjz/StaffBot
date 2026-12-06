import { useState } from "react";
import { Spinner } from "../ui/kit";
import { joinAnswers, type AskAnswers, type AskQuestion } from "../lib/askUser";

/**
 * sys:ask_user 的作答卡片：每题给候选选项（AI 决定，服务端限 4 个）+ 一个自由填写框，
 * 可多选（question.multi），也可以直接「跳过」。
 *
 * 为什么不是审批卡：追问要的是**答复**而不是批准/拒绝。审批卡把答案压成二元，
 * 模型永远拿不到用户真正想说的那句话。
 */
export function AskUserCard({ questions, submitting, onSubmit }: {
  questions: AskQuestion[];
  submitting: boolean;
  onSubmit: (answer: string) => void;
}) {
  const [picked, setPicked] = useState<Record<number, string[]>>({});
  const [custom, setCustom] = useState<Record<number, string>>({});
  const [err, setErr] = useState("");

  const answers: AskAnswers = {};
  questions.forEach((_, i) => {
    // 自由填写优先于选项：用户既然手写了，就以手写的为准。
    const typed = (custom[i] ?? "").trim();
    answers[i] = typed || (picked[i] ?? []).join("、");
  });
  const canSubmit = Object.values(answers).some((a) => a !== "");

  const toggle = (i: number, opt: string, multi: boolean) => {
    setErr("");
    setPicked((s) => {
      const cur = s[i] ?? [];
      if (!multi) return { ...s, [i]: cur[0] === opt ? [] : [opt] };
      return { ...s, [i]: cur.includes(opt) ? cur.filter((x) => x !== opt) : [...cur, opt] };
    });
  };

  const submit = () => {
    const text = joinAnswers(questions, answers);
    if (!text) {
      setErr("选一个选项或写点什么再提交；不想回答可以点「跳过」。");
      return;
    }
    onSubmit(text);
  };

  return (
    <div className="subcard" style={{ marginBottom: 8 }}>
      <div className="hint" style={{ marginBottom: 6 }}>Agent 需要你补充信息：</div>
      {questions.map((q, i) => (
        <div key={i} style={{ marginBottom: 10 }}>
          <div style={{ fontWeight: 550, marginBottom: 6 }}>
            {questions.length > 1 ? `${i + 1}. ` : ""}{q.question}
          </div>
          {(q.options ?? []).length > 0 && (
            <div className="pill-row" style={{ marginBottom: 6 }}>
              {(q.options ?? []).map((opt) => (
                <button key={opt} type="button" disabled={submitting}
                  className={"btn sm " + ((picked[i] ?? []).includes(opt) ? "primary" : "outline")}
                  onClick={() => toggle(i, opt, q.multi === true)}>
                  {opt}
                </button>
              ))}
            </div>
          )}
          <input className="inp" placeholder={q.multi ? "或自己填写（优先于上方选项）" : "或自己填写…"}
            value={custom[i] ?? ""} disabled={submitting}
            onChange={(e) => {
              setErr("");
              const v = e.target.value;
              setCustom((s) => ({ ...s, [i]: v }));
            }} />
        </div>
      ))}
      {err && <div className="hint" style={{ color: "var(--red)", marginBottom: 6 }}>{err}</div>}
      <div className="pill-row">
        <button type="button" className="btn primary sm" disabled={submitting || !canSubmit} onClick={submit}>
          {submitting ? <Spinner /> : null}提交回答
        </button>
        <button type="button" className="btn outline sm" disabled={submitting}
          onClick={() => onSubmit("未回答（用户跳过）")}>
          跳过
        </button>
      </div>
    </div>
  );
}
