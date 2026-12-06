import { useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { unwrap, useInvalidate } from "../api/queries";
import { roleLabel, useSession } from "../session";
import { Avatar } from "../ui/avatar";
import { ErrBar, Spinner } from "../ui/kit";

/** 我的记忆：个人资料卡 + GET/DELETE /me/memories（权限矩阵已收敛为静态三级角色）。 */
export function MyMemoriesPage() {
  const { session, isEnterpriseAdmin } = useSession();
  const invalidate = useInvalidate();
  const memories = useQuery({
    queryKey: ["me", "memories"],
    queryFn: async () => (await unwrap(await api.GET("/me/memories"))).memories ?? [],
  });
  const [msg, setMsg] = useState("");
  const forget = useMutation({
    mutationFn: async (id: string) => unwrap(await api.DELETE("/me/memories/{id}", { params: { path: { id } } })),
    onSuccess: () => { setMsg("已删除该条记忆"); invalidate(); memories.refetch(); },
    onError: (e) => setMsg(errText(e)),
  });

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">我的记忆</div>
          <div className="hint" style={{ marginTop: 2 }}>
            Agent 记住的关于你的稳定偏好与事实；严格按人隔离，群聊不会读到，可随时删除。
          </div>
        </div>
      </div>

      <ErrBar text={msg} ok onClose={() => setMsg("")} />

      <div className="banner-card">
        <Avatar name={session?.member.display_name} avatarURL={session?.member.avatar_url} size={44} />
        <div style={{ flex: 1, minWidth: 0 }}>
          <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
            <span style={{ fontSize: 14.5, fontWeight: 600 }}>{session?.member.display_name}</span>
            <span className={"field" + (isEnterpriseAdmin ? " accent" : "")}>
              <span className="v">{roleLabel(session?.primaryRole)}</span>
            </span>
            <span className="field"><span className="k">分组</span><span className="v">{session?.member.team_name || "未分组"}</span></span>
            <span className="field">
              <span className="k">直属</span>
              <span className="v">{session?.member.manager_name || "企业管理员"}</span>
            </span>
          </div>
        </div>
      </div>

      <div className="card" style={{ marginTop: 16 }}>
        <div className="card-h">
          <b>长期记忆</b>
          <span className="hint">按「人」隔离：群聊既不读也不写个人记忆。</span>
          <span className="right field"><span className="v">{memories.data?.length ?? 0} 条</span></span>
        </div>
        <div className="card-b" style={{ gap: 6 }}>
          {memories.isLoading ? <Spinner /> : null}
          {(memories.data ?? []).length === 0 && !memories.isLoading ? (
            <div className="hint">还没有任何记忆。Agent 明确记住你的偏好后会出现在这里。</div>
          ) : null}
          {(memories.data ?? []).map((m) => (
            <div className="perm-item" key={m.id}>
              <div className="meta">
                <div className="lbl">{m.category || "事实"}<span className="src">{m.updated_at?.slice(0, 10) ?? ""}</span></div>
                <div className="desc">{m.content}</div>
              </div>
              <button type="button" className="btn sm outline danger" disabled={!m.id}
                onClick={() => m.id && forget.mutate(m.id)}>删除</button>
            </div>
          ))}
        </div>
      </div>
    </>
  );
}
