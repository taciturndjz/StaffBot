import { describe, expect, it } from "vitest";
import { describeStatus, humanElapsed } from "./status";

describe("humanElapsed", () => {
  it("秒/分/小时", () => {
    expect(humanElapsed(12_000)).toBe("12 秒");
    expect(humanElapsed(192_000)).toBe("3 分 12 秒");
    expect(humanElapsed(240_000)).toBe("4 分");
    expect(humanElapsed(3_720_000)).toBe("1 小时 2 分");
  });
});

describe("describeStatus", () => {
  const now = 1_700_000_000_000;

  it("运行中带实时时长且要求刷新", () => {
    const v = describeStatus({ status: "running", startedAtMs: now - 192_000, now });
    expect(v).toMatchObject({ state: "running", label: "正在工作 · 3 分 12 秒", tone: "active", ticking: true });
  });

  it("暂停必须区分追问/表单/审批", () => {
    expect(describeStatus({ status: "paused", pending: "ask_user" }).label).toBe("等待你的回答");
    expect(describeStatus({ status: "paused", pending: "form_input" }).label).toBe("等待你填表");
    expect(describeStatus({ status: "paused", pending: "approval" }).label).toBe("等待人工确认");
    expect(describeStatus({ status: "paused" }).ticking).toBe(false);
  });

  it("终态显示总耗时且不刷新", () => {
    expect(describeStatus({ status: "succeeded", durationMs: 635_000 })).toMatchObject({
      label: "完成 · 共 10 分 35 秒", tone: "ok", ticking: false,
    });
    expect(describeStatus({ status: "failed" }).tone).toBe("bad");
  });
});
