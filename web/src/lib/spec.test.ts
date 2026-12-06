import { describe, expect, it } from "vitest";
import { buildAgentSpecFromQuickInput, normalizeSpec, specFromDsl, specHighlights, toolsFor } from "./spec";

describe("toolsFor", () => {
  it("dynamic_plan 是默认底座，能力叠加不重复", () => {
    expect(toolsFor(["dynamic_plan"])).toEqual(["todo_write", "sys:ask_user"]);
    expect(toolsFor(["knowledge_rag", "user_memory", "dynamic_plan"])).toEqual([
      "todo_write",
      "sys:ask_user",
      "knowledge.search",
      "memory.remember",
      "memory.forget",
    ]);
  });

  it("未勾选 dynamic_plan 也保留规划工具（与后端一致：模型必须能列计划）", () => {
    expect(toolsFor([])).toEqual(["todo_write", "sys:ask_user"]);
  });
});

describe("buildAgentSpecFromQuickInput", () => {
  it("产出规格与勾选能力一致", () => {
    const spec = buildAgentSpecFromQuickInput({
      name: "制度问答助手",
      keywords: "查差旅制度",
      capabilities: ["knowledge_rag", "user_memory", "human_approval"],
      sourceIds: ["ks-1", "ks-2"],
      modelRoute: "route:default-chat",
      permissionMode: "accept_edits",
    });
    expect(spec.identity.display_name).toBe("制度问答助手");
    expect(spec.identity.soul_md).toContain("查差旅制度");
    expect(spec.knowledge!.source_ids).toEqual(["ks-1", "ks-2"]);
    expect(spec.knowledge!.hybrid_enabled).toBe(true);
    expect(spec.memory!.long_term_enabled).toBe(true);
    // human_approval 只追加审批规则，不覆盖用户选的模式
    expect(spec.guardrails!.default_permission_mode).toBe("accept_edits");
    expect(spec.guardrails!.approval_rules).toHaveLength(1);
    expect(spec.guardrails!.budget!.max_steps).toBe(12);
  });

  it("未勾知识库时不挂 source_ids（不留下死引用）", () => {
    const spec = buildAgentSpecFromQuickInput({
      name: "x", keywords: "y", capabilities: ["dynamic_plan"], sourceIds: ["ks-1"], modelRoute: "", permissionMode: "",
    });
    expect(spec.knowledge!.source_ids).toEqual([]);
    expect(spec.memory!.long_term_enabled).toBe(false);
    expect(spec.guardrails!.approval_rules).toEqual([]);
    expect(spec.model.route).toBe("route:default-chat");
  });

  it("名称缺失时退回关键词/占位名，不产生空 display_name", () => {
    const spec = buildAgentSpecFromQuickInput({
      name: "  ", keywords: "", capabilities: [], sourceIds: [], modelRoute: "", permissionMode: "",
    });
    expect(spec.identity.display_name.trim().length).toBeGreaterThan(0);
  });

  it("把追问回答写进 SOUL.md（用户补充必须可追溯）", () => {
    const spec = buildAgentSpecFromQuickInput({
      name: "a", keywords: "b", capabilities: [], sourceIds: [], modelRoute: "", permissionMode: "",
      answers: [{ question: "主要给谁用？", answer: "研发一组" }],
    });
    expect(spec.identity.soul_md).toContain("研发一组");
  });
});

describe("normalizeSpec / specFromDsl", () => {
  it("补全可选字段，避免编辑器读 undefined", () => {
    const n = normalizeSpec({ identity: { display_name: "x" }, model: {} });
    expect(n.memory?.window_turns).toBe(6);
    expect(n.guardrails?.budget?.max_steps).toBe(12);
    expect(n.identity.suggested_questions).toEqual([]);
  });

  it("唯一文档类型：任何对象都按 AgentSpec 归一化，空值返回 null", () => {
    expect(specFromDsl(null)).toBeNull();
    expect(specFromDsl({ nodes: [] })?.identity.suggested_questions).toEqual([]);
    const spec = specFromDsl({ identity: { display_name: "x" }, model: {} });
    expect(spec?.identity.display_name).toBe("x");
  });
});

describe("specHighlights", () => {
  it("汇总名片上的关键状态", () => {
    const spec = buildAgentSpecFromQuickInput({
      name: "a", keywords: "b", capabilities: ["knowledge_rag", "user_memory"], sourceIds: ["k1"], modelRoute: "", permissionMode: "",
    });
    expect(specHighlights(spec)).toMatchObject({ sourceCount: 1, longTerm: true, hybrid: true, mode: "default", steps: 12 });
  });
});
