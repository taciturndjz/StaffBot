import { describe, expect, it } from "vitest";
import { errText, parseApprovalHint } from "./errors";

describe("parseApprovalHint", () => {
  it("只认 SB-AUTHZ-1010 + 完整 details", () => {
    const hint = parseApprovalHint({
      code: "SB-AUTHZ-1010",
      details: [{ required_permission: "member.manage", approval_kind: "access_share" }],
    });
    expect(hint).toEqual({ permission: "member.manage", kind: "access_share" });
  });

  it("其它错误码 / 缺字段 / null 一律返回 null（不猜）", () => {
    expect(parseApprovalHint({ code: "SB-EMP-1001" })).toBeNull();
    expect(parseApprovalHint({ code: "SB-AUTHZ-1010", details: [{ required_permission: "x" }] })).toBeNull();
    expect(parseApprovalHint(null)).toBeNull();
  });
});

describe("errText", () => {
  it("有 message 时优先展示 message", () => {
    expect(errText({ code: "SB-EMP-1002", message: "名称已存在" })).toBe("名称已存在");
  });

  it("把 details 拼成可读后缀", () => {
    expect(errText({ message: "校验未通过", details: [{ field: "n1", reason: "缺模型" }] })).toBe(
      "校验未通过 · n1 缺模型",
    );
  });

  it("断网合成错误给明确提示，而不是裸露错误码", () => {
    expect(errText({ code: "SB-NET-0001" })).toBe("网络不可用或后端未启动，请稍后重试");
  });

  it("空值兜底", () => {
    expect(errText(undefined)).toBe("请求失败");
    expect(errText({ code: "SB-RUN-1001" })).toBe("请求失败，请稍后重试");
  });
});
