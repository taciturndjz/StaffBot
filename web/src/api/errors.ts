/** 纯错误解析（无 DOM / 无依赖）：单独成文件，便于用 vitest 直接跑，不必拉起 jsdom。 */

export type ApprovalHint = { permission: string; kind: string };

/** 解析 SB-AUTHZ-1010：后端告诉你「缺哪个开关、走哪种审批」。 */
export function parseApprovalHint(error: unknown): ApprovalHint | null {
  const e = error as {
    code?: string;
    details?: { requires_approval?: string; required_permission?: string; approval_kind?: string }[];
  };
  if (!e || e.code !== "SB-AUTHZ-1010" || !e.details?.length) return null;
  const d = e.details.find((x) => x.required_permission && x.approval_kind);
  if (!d) return null;
  return { permission: d.required_permission ?? "", kind: d.approval_kind ?? "" };
}

/**
 * 统一把 openapi-fetch 的 error 体转成可读文案。
 * 只给用户看 message（内部错误码 SB-XXX-NNNN 不裸露，服务端日志里可查）；
 * 唯一例外是断网合成的 SB-NET-0001，它本身就是给用户看的一句话。
 */
export function errText(error: unknown): string {
  if (!error) return "请求失败";
  const e = error as { code?: string; message?: string; details?: { field?: string; reason?: string }[] };
  const msg = (e.message ?? "").trim();
  const details = e.details?.length ? " · " + e.details.map((d) => `${d.field ?? ""} ${d.reason ?? ""}`).join("；") : "";
  if (msg) return msg + details;
  return e.code === "SB-NET-0001" ? "网络不可用或后端未启动，请稍后重试" : "请求失败，请稍后重试";
}
