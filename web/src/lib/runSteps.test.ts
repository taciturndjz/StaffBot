import { describe, expect, it } from "vitest";
import { buildTrace, formatDuration } from "./runSteps";

describe("buildTrace", () => {
  it("思考块与工具调用按 seq 交替，答案 delta 不进时间线", () => {
    const ev = [
      { seq: 1, type: "run.started", occurred_at_ms: 1000, data: {} },
      { seq: 2, type: "run.node.delta", data: { kind: "reasoning", delta: "先看" } },
      { seq: 3, type: "run.node.delta", data: { kind: "reasoning", delta: "日志" } },
      { seq: 4, type: "run.tool.call", data: { tool: "shell.exec", args_brief: "ls -1", args_hash: "abcdef123456" } },
      { seq: 5, type: "run.tool.result", data: { tool: "shell.exec", error: false } },
      { seq: 6, type: "run.node.delta", data: { kind: "reasoning", delta: "再读文件" } },
      { seq: 7, type: "run.tool.call", data: { tool: "fs.read", args_brief: "", args_hash: "1234567890ab" } },
      { seq: 8, type: "run.tool.result", data: { tool: "fs.read", error: true } },
      { seq: 9, type: "run.node.delta", data: { delta: "结论是 2" } },
      { seq: 10, type: "run.succeeded", occurred_at_ms: 256000, data: {} },
    ];
    const t = buildTrace(ev);
    expect(t.items.map((i) => i.kind)).toEqual(["think", "tool", "think", "tool"]);
    expect(t.items[0]).toMatchObject({ kind: "think", text: "先看日志" });
    expect(t.items[1]).toMatchObject({ kind: "tool", label: "执行命令", detail: "ls -1" });
    expect(t.items[3]).toMatchObject({ kind: "tool", label: "读取文件", detail: "12345678", bad: true });
    expect(t.tools).toBe(2);
    expect(t.label).toBe("工作了 4 分 15 秒 · 2 次工具调用");
  });

  it("拦截类事件单独成行并标红", () => {
    const t = buildTrace([{ seq: 9, type: "run.tool.denied", data: { tool: "shell.exec" } }]);
    expect(t.items[0]).toMatchObject({ kind: "note", label: "工具被拒绝", detail: "shell.exec", bad: true });
  });

  it("空事件不产生时间线", () => {
    expect(buildTrace([]).items).toEqual([]);
    expect(buildTrace(undefined).items).toEqual([]);
  });
});

describe("formatDuration", () => {
  it("秒 / 分 / 分秒", () => {
    expect(formatDuration(12_000)).toBe("12 秒");
    expect(formatDuration(240_000)).toBe("4 分");
    expect(formatDuration(256_000)).toBe("4 分 16 秒");
  });
});
