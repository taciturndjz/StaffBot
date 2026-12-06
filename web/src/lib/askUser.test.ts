import { describe, expect, it } from "vitest";
import { joinAnswers, questionsOf } from "./askUser";

describe("joinAnswers", () => {
  it("单题直接返回答案", () => {
    expect(joinAnswers([{ question: "选哪条产线？", options: ["真空", "低温"] }], { 0: "真空" })).toBe("真空");
  });

  it("多题拼成逐行对应", () => {
    const qs = [{ question: "哪条产线？" }, { question: "看哪个指标？" }];
    expect(joinAnswers(qs, { 0: "真空", 1: "告警数" })).toBe("1. 哪条产线？ → 真空\n2. 看哪个指标？ → 告警数");
  });

  it("没答返回空（调用方据此禁用提交）", () => {
    expect(joinAnswers([{ question: "q" }], {})).toBe("");
  });
});

describe("questionsOf", () => {
  it("过滤空问题并保留多选标记", () => {
    const got = questionsOf({ questions: [{ question: "q1", options: ["a", ""], multi: true }, { question: "  " }] });
    expect(got).toEqual([{ question: "q1", options: ["a"], multi: true }]);
  });

  it("非数组返回空", () => {
    expect(questionsOf({ questions: "x" })).toEqual([]);
    expect(questionsOf(undefined)).toEqual([]);
  });
});
