import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { AgentStudio } from "../components/AgentStudio";
import { Playground } from "../components/Playground";
import { normalizeSpec, specFromDsl } from "../lib/spec";
import { useSession } from "../session";
import { Avatar } from "../ui/avatar";
import { ErrBar, PROVIDER_LABEL, Seg, Spinner, Status, Switch } from "../ui/kit";
import { ChevronRight, Plug } from "../ui/icons";

type Employee = components["schemas"]["Employee"];
type Channel = components["schemas"]["Channel"];
type Scope = "only_me" | "specific" | "team" | "all";

const SCOPE_LABEL: Record<Scope, string> = {
  only_me: "仅自己可见",
  specific: "指定成员",
  team: "本团队共享",
  all: "全企业公开",
};

const PROVIDER_GLYPH: Record<string, string> = { feishu: "飞", dingtalk: "钉", webhook: "W", web: "W" };
const PROVIDER_ORDER: Record<string, number> = { feishu: 0, dingtalk: 1, webhook: 2, web: 3 };

export function AgentDetailPage({ id, from, onBack, onOpenList, onChannels }: {
  id: string;
  from?: "plaza" | "mine" | "governance";
  onBack: () => void;
  onOpenList: () => void;
  /** 有渠道管理权限时提供给右栏「渠道管理」入口。 */
  onChannels?: () => void;
}) {
  const { session, can } = useSession();
  // 拥有者的默认视图是「使用与测试」（能立刻发消息验证），编排退到第二个入口。
  const [view, setView] = useState<"use" | "studio">("use");
  const [imBusy, setImBusy] = useState("");
  const [imErr, setImErr] = useState("");

  const { data, error, isLoading, refetch } = useQuery({
    queryKey: qk.agent(id),
    queryFn: async () => unwrap(await api.GET("/agents/{id}", { params: { path: { id } } })),
  });
  const catalog = useQuery({
    queryKey: qk.catalog,
    queryFn: async () => unwrap(await api.GET("/channels/catalog")),
  });

  const agent: Employee | null = data ?? null;

  if (isLoading && !agent) return <div className="list"><div className="empty"><Spinner /></div></div>;
  if (!agent) {
    return (
      <>
        <ErrBar text={error?.message || "Agent 不存在或无权访问"} />
        <button type="button" className="btn outline" onClick={onOpenList}>返回列表</button>
      </>
    );
  }

  const isOwner = agent.owner_id === session?.member.id;
  const useMode = from === "plaza" && !isOwner;
  // 唯一文档类型：没有 dsl 的历史草稿按「名称已知、其余默认」渲染，读不出就不展示细节。
  const spec = specFromDsl(agent.dsl) ?? normalizeSpec({
    identity: { display_name: agent.display_name ?? "", soul_md: "" },
    model: { route: "route:default-chat" },
  });
  const canEdit = isOwner || Boolean(session?.isEnterpriseAdmin) || can("workspace.employee_govern");
  const bindings = agent.channels ?? [];
  const bound = new Map(bindings.map((b) => [b.channel_id ?? "", b]));
  const channelList: Channel[] = [...(catalog.data ?? [])].sort(
    (a, b) => (PROVIDER_ORDER[a.provider ?? ""] ?? 9) - (PROVIDER_ORDER[b.provider ?? ""] ?? 9),
  );

  const bindChannel = async (c: Channel, on: boolean) => {
    const cid = c.channel_id ?? "";
    const current = bindings.map((b) => b.channel_id ?? "").filter(Boolean);
    const next = on ? [...new Set([...current, cid])] : current.filter((x) => x !== cid);
    setImBusy(cid);
    setImErr("");
    const res = await api.PUT("/agents/{id}/channels", {
      params: { path: { id } },
      body: { channel_ids: next, trigger_rule: bindings[0]?.trigger_rule },
    });
    setImBusy("");
    if (res.error) {
      setImErr(errText(res.error));
      return;
    }
    await refetch();
  };

  // 两个视图共用同一页头：切换器始终在，随时可以切回「使用与测试」。
  const head = (
    <div className="page-head">
      <div className="bar" style={{ gap: 10, minWidth: 0 }}>
        <Avatar name={agent.display_name} avatarURL={spec.identity.avatar} size={34} />
        <div style={{ minWidth: 0 }}>
          <div className="h1">{agent.display_name}</div>
          <div className="hint" style={{ marginTop: 2 }}>{spec.identity.display_name ? `由 ${agent.owner_name || "创建者"} 配置的 Agent` : "随时发一句试试看"}</div>
        </div>
      </div>
      <div className="page-tools">
        <Status value={agent.status} />
        {canEdit && (
          <Seg<"use" | "studio">
            value={view}
            onChange={setView}
            options={[
              { value: "use", label: "使用与测试" },
              { value: "studio", label: "编排" },
            ]}
          />
        )}
        <button type="button" className="btn outline" onClick={useMode ? onBack : onOpenList}>{useMode ? "返回广场" : "返回列表"}</button>
      </div>
    </div>
  );

  /* ---------- 使用态（广场点他人 Agent / 拥有者主动「使用与测试」）：左对话 + 右信息栏 ---------- */
  if (view === "use" || !canEdit) {
    return (
      <>
        {head}

        <div className="detail-split">
          <div className="detail-chat">
            <div className="card detail-chat-card">
              <Playground
                agentId={id}
                title="试聊（真实运行一次）"
                agentName={agent.display_name}
                avatar={spec.identity.avatar}
                openingStatement={spec.identity.opening_statement}
                suggestedQuestions={spec.identity.suggested_questions ?? []}
                convStoreKey={`sb.conv.${session?.member.id ?? "anon"}.${id}`}
                modeSwitch
              />
            </div>
          </div>

          <aside className="detail-rail">
            <div className="card">
              <div className="card-h"><b>Agent 简介</b></div>
              <div className="card-b">
                <div className="bar">
                  <Avatar name={agent.owner_name} avatarURL={agent.owner_avatar} size={30} />
                  <div>
                    <div style={{ fontSize: 13, fontWeight: 500 }}>{agent.owner_name || "—"}</div>
                    <div className="hint">{agent.owner_email}</div>
                  </div>
                </div>
                <div className="kv"><span>团队</span><b>{agent.team_name || "—"}</b></div>
                <div className="kv"><span>可见范围</span><b>{SCOPE_LABEL[(agent.visibility_scope as Scope) ?? "only_me"] ?? "—"}</b></div>
                <div className="kv">
                  <span>知识库</span>
                  <b>
                    {(spec.knowledge.source_ids ?? []).length > 0 ? `${(spec.knowledge.source_ids ?? []).length} 个知识源` : "未接入"}
                  </b>
                </div>
                <div className="kv"><span>多轮记忆</span><b>{spec.memory.enabled ? `保留 ${spec.memory.window_turns} 轮${spec.memory.auto_compact ? " · 自动压缩" : ""}` : "单轮"}</b></div>
                <div className="kv"><span>收藏</span><b>{agent.favorite_count ?? 0}</b></div>
              </div>
            </div>

            <div className="card">
              <div className="card-h">
                <span className="bar" style={{ gap: 6 }}>
                  <Plug size={13} />
                  <b>接入 IM 机器人</b>
                  <span className="tag">{bindings.length} 已接入</span>
                </span>
                <span className="right">
                  {onChannels && (
                    <button type="button" className="btn sm ghost" onClick={onChannels}>渠道管理<ChevronRight size={11} /></button>
                  )}
                </span>
              </div>
              <div className="card-b" style={{ gap: 8 }}>
                {!catalog.data ? (
                  catalog.isLoading
                    ? <div className="hint"><Spinner /> 加载渠道…</div>
                    : <div className="hint">渠道目录暂不可用，请稍后重试。</div>
                ) : channelList.length === 0 ? (
                  <div className="hint">还没有可接入的渠道。请先让管理员在「IM 渠道接入」中添加飞书 / 钉钉 / Webhook 渠道。</div>
                ) : (
                  <div className="im-list">
                    {channelList.map((c) => {
                      const cid = c.channel_id ?? "";
                      const on = bound.has(cid);
                      const label = PROVIDER_LABEL[c.provider ?? ""] ?? c.provider ?? "";
                      return (
                        <div className={"im-row" + (on ? " on" : "")} key={cid}>
                          <span className={"im-ic " + (c.provider ?? "webhook")}>{PROVIDER_GLYPH[c.provider ?? ""] ?? "W"}</span>
                          <span className="im-who">
                            <b>{label}</b>
                            <span className="hint mono">{c.provider_tenant_id || cid.slice(0, 8) || "—"}</span>
                          </span>
                          {c.status !== "active" ? (
                            <span className="st bad"><i />已停用</span>
                          ) : canEdit ? (
                            <Switch on={on} disabled={imBusy === cid} label={`${on ? "断开" : "接入"}${label}`}
                              onToggle={() => void bindChannel(c, !on)} />
                          ) : (
                            <span className={"st" + (on ? " ok" : "")}><i />{on ? "已接入" : "未接入"}</span>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
                <ErrBar text={imErr} onClose={() => setImErr("")} />
                <div className="hint">
                  {canEdit
                    ? "打开开关即绑定 / 解绑：该 Agent 会以渠道的机器人身份被 @ 唤醒，可以直接在群里对话。"
                    : "仅创建者或管理员可变更接入；接入后在对应 IM 群里 @ 机器人即可唤醒。"}
                </div>
              </div>
            </div>

            <div className="card">
              <div className="card-b rail-btns">
                {canEdit && (
                  <button type="button" className="btn outline" onClick={() => setView("studio")}>进入详细配置 →</button>
                )}
              </div>
            </div>
          </aside>
        </div>

      </>
    );
  }

  /* ---------- 编排态：与创建页共用完整 Agent Studio，页头保留切换器可随时切回 ---------- */
  return (
    <>
      {head}
      <AgentStudio
        agentId={id}
        initialAgent={agent}
        onDeleted={onOpenList}
      />
    </>
  );
}