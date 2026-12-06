import { describe, expect, it } from "vitest";
import { answeredRounds, latestUnansweredTask, pickPending } from "./pending";

describe("pickPending", () => {
  // 真实数据：一次 run 追问了三轮，前两条已作答，只有最后一条还在等。
  const rows = [
    { run_id: "r1", task_id: "ask-1", status: "answered", created_at: "2026-12-06T08:35:32Z" },
    { run_id: "r1", task_id: "ask-2", status: "answered", created_at: "2026-12-06T08:35:36Z" },
    { run_id: "r1", task_id: "ask-3", status: "pending", created_at: "2026-12-06T08:41:00Z" },
  ];

  it("只认 status=pending，忽略已作答的历史", () => {
    expect(pickPending(rows, "r1")?.task_id).toBe("ask-3");
  });

  it("多条 pending（并发兜底）时取最新", () => {
    const dup = [...rows, { run_id: "r1", task_id: "ask-4", status: "pending", created_at: "2026-12-06T08:50:00Z" }];
    expect(pickPending(dup, "r1")?.task_id).toBe("ask-4");
  });

  it("别的 run 的待办不会串台", () => {
    expect(pickPending(rows, "r2")).toBeUndefined();
    expect(pickPending(rows, undefined)).toBeUndefined();
    expect(pickPending(undefined, "r1")).toBeUndefined();
  });
});

describe("latestUnansweredTask（普通成员降级路径）", () => {
  // 真实事件形态：三次追问，前两次作答时发了 run.resumed（带 task_id）。
  const ev = [
    { seq: 204, type: "run.approval.required", data: { task_id: "ask-1", interaction_kind: "ask_user", payload: { questions: [{ question: "第1题" }] } } },
    { seq: 210, type: "run.resumed", data: { task_id: "ask-1", decision: "x" } },
    { seq: 359, type: "run.approval.required", data: { task_id: "ask-2", interaction_kind: "ask_user", payload: { questions: [{ question: "第2题" }] } } },
    { seq: 370, type: "run.resumed", data: { task_id: "ask-2", decision: "y" } },
    { seq: 376, type: "run.approval.required", data: { task_id: "ask-3", interaction_kind: "ask_user", payload: { questions: [{ question: "第3题" }] } } },
  ];

  it("返回最后一个未作答的那条（而不是最早那条）", () => {
    expect(latestUnansweredTask(ev)?.task_id).toBe("ask-3");
  });

  it("全部作答完毕时返回 undefined", () => {
    const done = [...ev, { seq: 380, type: "run.resumed", data: { task_id: "ask-3" } }];
    expect(latestUnansweredTask(done)).toBeUndefined();
  });

  it("空事件安全", () => {
    expect(latestUnansweredTask(undefined)).toBeUndefined();
    expect(latestUnansweredTask([])).toBeUndefined();
  });
});

describe("answeredRounds", () => {
  it("按 task_id 配对题目与答案，保留历史轮次", () => {
    const ev = [
      { seq: 1, type: "run.approval.required", data: { task_id: "ask-1", interaction_kind: "ask_user", questions: [{ question: "第1题" }, { question: "第2题" }] } },
      { seq: 2, type: "run.resumed", data: { task_id: "ask-1", decision: "1. 第1题 → 选项A\n2. 第2题 → 选项B" } },
      { seq: 3, type: "run.approval.required", data: { task_id: "ask-2", interaction_kind: "ask_user", questions: [{ question: "第3题" }] } },
    ];
    const rounds = answeredRounds(ev);
    expect(rounds).toHaveLength(1);
    expect(rounds[0].taskID).toBe("ask-1");
    expect(rounds[0].questions).toEqual(["第1题", "第2题"]);
    expect(rounds[0].answer).toContain("第2题 → 选项B");
  });

  it("没作答的轮次不算历史", () => {
    const ev = [{ seq: 3, type: "run.approval.required", data: { task_id: "ask-9", interaction_kind: "ask_user", questions: [{ question: "q" }] } }];
    expect(answeredRounds(ev)).toEqual([]);
  });
});
