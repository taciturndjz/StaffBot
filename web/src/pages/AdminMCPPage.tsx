import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { Bolt, Check, Plus, Trash } from "../ui/icons";
import { ConfirmModal, ErrBar, Modal, Req, Spinner, Switch, fmtTime } from "../ui/kit";

type MCPServer = components["schemas"]["MCPServer"];
type MCPTestResult = components["schemas"]["MCPTestResult"];

type Draft = {
  name: string;
  endpoint_url: string;
  auth_mode: "none" | "bearer" | "obo";
  credentials: string;
  allow_service_fallback: boolean;
  enabled: boolean;
  timeout_ms: number;
};

const emptyDraft: Draft = {
  name: "", endpoint_url: "", auth_mode: "none", credentials: "",
  allow_service_fallback: false, enabled: true, timeout_ms: 15000,
};

/**
 * MCP Server 管理（#/admin/mcp）。
 * 列表接口不返回凭据（只有 has_credentials）；编辑时不填凭据 = 保留原值。
 */
export function AdminMCPPage() {
  const invalidate = useInvalidate();
  const listQuery = useQuery({
    queryKey: qk.mcpServers,
    queryFn: async () => unwrap(await api.GET("/admin/mcp-servers")),
  });
  const servers: MCPServer[] = listQuery.data?.servers ?? [];

  const [draft, setDraft] = useState<Draft | null>(null);
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");
  const [testFor, setTestFor] = useState<string | null>(null);
  const [testResult, setTestResult] = useState<MCPTestResult | null>(null);
  const [delFor, setDelFor] = useState<string | null>(null);

  const patch = (next: Partial<Draft>) => setDraft((d) => (d ? { ...d, ...next } : d));

  const save = async () => {
    if (!draft) return;
    setBusy("save");
    setErr("");
    const res = await api.POST("/admin/mcp-servers", {
      body: {
        name: draft.name.trim(),
        endpoint_url: draft.endpoint_url.trim(),
        auth_mode: draft.auth_mode,
        credentials: draft.credentials || undefined,
        allow_service_fallback: draft.allow_service_fallback,
        enabled: draft.enabled,
        timeout_ms: draft.timeout_ms,
      },
    });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setDraft(null);
    setMsg("已保存（凭据只写不读，页面不会再显示它）");
    invalidate();
  };

  const test = async (name: string) => {
    setTestFor(name);
    setTestResult(null);
    setErr("");
    const res = await api.POST("/admin/mcp-servers/{name}/test", { params: { path: { name } } });
    if (res.error) {
      setTestFor(null);
      setErr(errText(res.error));
      return;
    }
    setTestResult(res.data as MCPTestResult);
  };

  const remove = async (name: string) => {
    setBusy("delete");
    const res = await api.DELETE("/admin/mcp-servers/{name}", { params: { path: { name } } });
    setBusy("");
    setDelFor(null);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg("已删除");
    invalidate();
  };

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">外部工具（MCP）</div>
          <div className="hint">
            接入企业内部 MCP Server（Streamable HTTP）。工具默认按「不可信 + 写操作」对待：
            调用前过权限模式与审批规则，出站还受 SSRF 白名单约束。
          </div>
        </div>
        <div className="page-tools">
          <button type="button" className="btn primary" onClick={() => setDraft({ ...emptyDraft })}>
            <Plus size={13} />新增 MCP Server
          </button>
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />

      <div className="list">
        {listQuery.isLoading ? (
          <div className="empty"><Spinner /></div>
        ) : servers.length === 0 ? (
          <div className="empty">
            <b>还没有接入任何 MCP Server</b>
            <p>接入后，勾选了它的 Agent 会通过 tool_search 按需加载这些外部工具。</p>
          </div>
        ) : (
          servers.map((s) => (
            <div key={s.name} className="row">
              <div className="bar" style={{ gap: 10, minWidth: 0 }}>
                <Bolt size={16} />
                <div style={{ minWidth: 0 }}>
                  <div className="bar" style={{ gap: 8 }}>
                    <b>{s.name}</b>
                    <span className="tag">{s.auth_mode}</span>
                    {s.allow_service_fallback && <span className="tag">允许降级</span>}
                    {!s.enabled && <span className="st bad"><i />已停用</span>}
                    {s.has_credentials ? <span className="st ok"><i />已配置凭据</span> : null}
                  </div>
                  <div className="hint mono" style={{ overflow: "hidden", textOverflow: "ellipsis" }}>
                    {s.endpoint_url}
                  </div>
                </div>
              </div>
              <div className="pill-row">
                {s.updated_at && <span className="hint">{fmtTime(s.updated_at)}</span>}
                <button type="button" className="btn sm outline" disabled={busy !== ""} onClick={() => void test(s.name)}>
                  {testFor === s.name ? <Spinner /> : <Check size={12} />}测试连通
                </button>
                <button type="button" className="btn sm outline" onClick={() => setDraft({
                  name: s.name,
                  endpoint_url: s.endpoint_url ?? "",
                  auth_mode: (s.auth_mode as Draft["auth_mode"]) ?? "none",
                  credentials: "",
                  allow_service_fallback: Boolean(s.allow_service_fallback),
                  enabled: Boolean(s.enabled),
                  timeout_ms: s.timeout_ms ?? 15000,
                })}>编辑</button>
                <button type="button" className="btn sm danger" onClick={() => setDelFor(s.name ?? "")}>
                  <Trash size={12} />
                </button>
              </div>
            </div>
          ))
        )}
      </div>

      {testFor && (
        <Modal title={`连通测试：${testFor}`} onClose={() => { setTestFor(null); setTestResult(null); }}
          footer={<button type="button" className="btn outline" onClick={() => { setTestFor(null); setTestResult(null); }}>关闭</button>}>
          {testResult == null ? (
            <div className="empty"><Spinner /><b>正在连接…（10s 超时）</b></div>
          ) : (
            <div className="stack" style={{ gap: 8 }}>
              <div className={"st " + (testResult.ok ? "ok" : "bad")}><i />{testResult.message}</div>
              {(testResult.tool_names ?? []).length > 0 && (
                <>
                  <div className="hint">拉到的工具（前 20 个）：</div>
                  <div className="pill-row">
                    {(testResult.tool_names ?? []).map((n) => <span key={n} className="tag mono">{n}</span>)}
                  </div>
                </>
              )}
            </div>
          )}
        </Modal>
      )}

      {draft && (
        <Modal title={draft.name ? `编辑 MCP Server：${draft.name}` : "新增 MCP Server"} width={620}
          onClose={() => setDraft(null)}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setDraft(null)}>取消</button>
              <button type="button" className="btn primary"
                disabled={busy !== "" || !draft.name.trim() || !draft.endpoint_url.trim()}
                onClick={() => void save()}>
                {busy === "save" ? <Spinner /> : <Check size={13} />}保存
              </button>
            </>
          }>
          <div className="editor">
            <label>服务名 <Req /></label>
            <input className="inp mono" value={draft.name} placeholder="crm / ops-cmdb（小写字母数字-_）"
              onChange={(e) => patch({ name: e.target.value })} />
            <label>Endpoint（Streamable HTTP）<Req /></label>
            <input className="inp mono" value={draft.endpoint_url} placeholder="https://mcp.example.com/mcp"
              onChange={(e) => patch({ endpoint_url: e.target.value })} />
            <div className="hint">只允许 https；内网明文 http 需在服务端 SB_MCP_ALLOWLIST 显式放行（SSRF 白名单）。</div>

            <label>鉴权方式</label>
            <select className="inp" value={draft.auth_mode}
              onChange={(e) => patch({ auth_mode: e.target.value as Draft["auth_mode"] })}>
              <option value="none">none（匿名）</option>
              <option value="bearer">bearer（服务账号令牌）</option>
              <option value="obo">obo（以提问人身份调用）</option>
            </select>

            {draft.auth_mode !== "none" && (
              <>
                <label>凭据（{draft.name ? "留空表示不修改" : "必填"}）</label>
                <input className="inp" type="password" value={draft.credentials}
                  placeholder="只写不读：保存后接口只返回「已配置」" autoComplete="new-password"
                  onChange={(e) => patch({ credentials: e.target.value })} />
              </>
            )}

            {draft.auth_mode === "obo" && (
              <div className="bar">
                <Switch on={draft.allow_service_fallback}
                  onToggle={() => patch({ allow_service_fallback: !draft.allow_service_fallback })}
                  label="OBO 不可用时降级为服务账号（结果会显式标注降级）" />
              </div>
            )}

            <label>超时（毫秒）</label>
            <input className="inp" type="number" min={1000} max={60000} value={draft.timeout_ms}
              onChange={(e) => patch({ timeout_ms: Number(e.target.value) || 15000 })} />

            <div className="bar">
              <Switch on={draft.enabled} onToggle={() => patch({ enabled: !draft.enabled })} label="启用" />
            </div>
          </div>
        </Modal>
      )}

      {delFor && (
        <ConfirmModal title="删除这个 MCP Server？" danger confirmText="删除"
          body={<>删除后，勾选了「{delFor}」的 Agent 将不再看到它的工具（已产生的运行记录不受影响）。</>}
          onCancel={() => setDelFor(null)} onConfirm={() => void remove(delFor)} />
      )}
    </>
  );
}
