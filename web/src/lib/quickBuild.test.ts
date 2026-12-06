import { describe, expect, it } from "vitest";
import { allAnswered, answerOf, collectAnswers, dropAsked, initialDraft, questionKey } from "./quickBuild";

const qs = [
  { id: "audience", text: "给谁用？", options: ["我自己", "我的团队"], recommended: "我的团队" },
  { id: "style", text: "怎么答？", options: ["简洁", "分点"], recommended: "简洁" },
  { text: "需要资料吗？", options: ["需要", "不需要"] }, // 无 id：退化用题干做 key
];

describe("initialDraft", () => {
  it("每题预填推荐值（无推荐则取第一个选项）", () => {
    const d = initialDraft(qs);
    expect(d.audience.picked).toBe("我的团队");
    expect(d.style.picked).toBe("简洁");
    expect(d["需要资料吗？"].picked).toBe("需要");
  });
});

describe("answerOf", () => {
  it("自定义输入优先于选项", () => {
    const d = { audience: { picked: "我的团队", custom: "只给值班同学" } };
    expect(answerOf(qs[0], d)).toBe("只给值班同学");
  });
  it("没答案返回空串（不编造默认值）", () => {
    expect(answerOf(qs[0], {})).toBe("");
  });
});

describe("allAnswered", () => {
  it("有题未答即为 false", () => {
    const d = initialDraft(qs);
    d.style = { picked: "", custom: "" };
    expect(allAnswered(qs, d)).toBe(false);
  });
  it("全部有答案即为 true", () => {
    expect(allAnswered(qs, initialDraft(qs))).toBe(true);
  });
});

describe("collectAnswers", () => {
  it("一次收齐多题并按题序排列（保留历史）", () => {
    const prev = [{ question: "上一轮", answer: "旧答案" }];
    const got = collectAnswers(qs, initialDraft(qs), prev);
    expect(got).toHaveLength(4);
    expect(got[0]).toEqual({ question: "上一轮", answer: "旧答案" });
    expect(got.slice(1).map((x) => x.question)).toEqual(["给谁用？", "怎么答？", "需要资料吗？"]);
    expect(got[1].answer).toBe("我的团队");
  });

  it("未答的题被跳过而不是填默认值", () => {
    const d = initialDraft(qs);
    d.style = { picked: "", custom: "" };
    const got = collectAnswers(qs, d);
    expect(got.map((x) => x.question)).toEqual(["给谁用？", "需要资料吗？"]);
  });
});

describe("dropAsked", () => {
  it("过滤掉本轮已问过的题（防重复追问）", () => {
    const next = [{ text: "给谁用？" }, { text: "新问题？" }];
    expect(dropAsked(next, qs).map((q) => q.text)).toEqual(["新问题？"]);
  });
});

describe("questionKey", () => {
  it("优先 id，无 id 用题干", () => {
    expect(questionKey(qs[0])).toBe("audience");
    expect(questionKey(qs[2], 2)).toBe("需要资料吗？");
  });
});
