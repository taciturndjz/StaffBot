import { useCallback } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { errText } from "./client";

/** openapi-fetch 的 {data,error} → 数据或可抛出的 Error（TanStack Query 用）。 */
export function unwrap<T>(res: { data?: T; error?: unknown }): T {
  if (res.error || res.data === undefined) {
    throw new Error(errText(res.error) || "请求失败");
  }
  return res.data;
}

/** 查询键：所有读取都从这里取，失效时统一 invalidate。 */
export const qk = {
  catalog: ["channels", "catalog"] as const,
  channels: ["channels", "list"] as const,
  agents: (view: string) => ["agents", view] as const,
  agent: (id: string) => ["agent", id] as const,
  skills: ["skills", "list"] as const,
  mcpServers: ["mcp", "servers"] as const,
  approvals: ["approvals", "pending"] as const,
  myApprovals: ["approvals", "mine"] as const,
  remindCandidates: (id: string) => ["approvals", id, "remind-candidates"] as const,
  pendingRuns: ["runs", "pending-approvals"] as const,
  members: ["members"] as const,
  directory: ["directory", "members"] as const,
  teams: ["teams", "public"] as const,
  adminAgents: (scope: string) => ["admin-agents", scope] as const,
  audit: (action: string) => ["audit", action] as const,
  badges: ["badges"] as const,
  modelRoutes: ["models", "routes"] as const,
  adminModelRoutes: ["admin", "model-routes"] as const,
  // Trace 透视台（Playground / 运行详情）。
  runTrace: (runId: string) => ["runs", runId, "trace"] as const,
};

/** 任何写操作后调用：让列表、角标、渠道计数一起重新取数。 */
export function useInvalidate() {
  const qc = useQueryClient();
  return useCallback(() => {
    void qc.invalidateQueries();
  }, [qc]);
}
