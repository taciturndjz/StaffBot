import createClient, { type Middleware } from "openapi-fetch";
import type { paths } from "./schema";

let token = localStorage.getItem("sb_token") ?? "";

/**
 * 网络失败（断网/服务未起）时 fetch 会 reject；openapi-fetch 不会把它变成 {error}。
 * 这里合成 503 错误体，让所有页面的 ErrorBar 都能给出明确提示，而不是卡在 loading。
 */
const safeFetch: typeof fetch = async (input) => {
  try {
    return await fetch(input);
  } catch {
    return new Response(
      JSON.stringify({ code: "SB-NET-0001", message: "网络不可用或后端未启动，请稍后重试" }),
      { status: 503, headers: { "Content-Type": "application/json" } },
    );
  }
};

export const api = createClient<paths>({ baseUrl: "/api/console/v1", fetch: safeFetch });

const auth: Middleware = {
  onRequest({ request }) {
    if (token) request.headers.set("Authorization", `Bearer ${token}`);
    return request;
  },
};
api.use(auth);

export function setToken(t: string) {
  token = t;
  localStorage.setItem("sb_token", t);
}

export function getToken() {
  return token;
}

export function clearToken() {
  token = "";
  localStorage.removeItem("sb_token");
}

export { parseApprovalHint, errText } from "./errors";
export type { ApprovalHint } from "./errors";
