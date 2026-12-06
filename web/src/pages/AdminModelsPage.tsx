import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap, useInvalidate } from "../api/queries";
import type { components } from "../api/schema";
import { Bolt, Check, Globe, Plus, Search, Trash } from "../ui/icons";
import { ConfirmModal, Empty, ErrBar, Modal, Req, Spinner, Switch, fmtTime } from "../ui/kit";

type ModelRoute = components["schemas"]["ModelRoute"];
type ModelRouteInput = components["schemas"]["ModelRouteInput"];

const PROVIDER_PRESETS: Record<string, { label: string; baseURL: string; model: string }> = {
  openai: { label: "OpenAI", baseURL: "https://api.openai.com/v1", model: "gpt-4o-mini" },
  deepseek: { label: "DeepSeek", baseURL: "https://api.deepseek.com/v1", model: "deepseek-chat" },
  qwen: { label: "通义千问 (DashScope)", baseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", model: "qwen-plus" },
  doubao: { label: "豆包 / 火山方舟", baseURL: "https://ark.cn-beijing.volces.com/api/v3", model: "doubao-1-5-pro-32k" },
  custom: { label: "自定义 OpenAI 兼容网关", baseURL: "", model: "" },
  stub: { label: "本地模拟 (Dry-Run)", baseURL: "", model: "staffbot-local" },
};

const EMPTY_FORM: ModelRouteInput = {
  name: "",
  display_name: "",
  description: "",
  provider: "deepseek",
  model_name: "deepseek-chat",
  base_url: "https://api.deepseek.com/v1",
  api_key: "",
  fallback_model: "",
  is_default: false,
  dry_run: false,
  status: "active",
};

export function AdminModelsPage() {
  const invalidate = useInvalidate();
  const routesQuery = useQuery({
    queryKey: qk.adminModelRoutes,
    queryFn: async () => unwrap(await api.GET("/admin/model-routes")),
  });
  const allRoutes: ModelRoute[] = routesQuery.data ?? [];
  const [q, setQ] = useState("");
  const needle = q.trim().toLowerCase();
  const routes = allRoutes.filter((r) => !needle
    || (r.display_name ?? "").toLowerCase().includes(needle)
    || (r.name ?? "").toLowerCase().includes(needle)
    || (r.provider ?? "").toLowerCase().includes(needle)
    || (r.model_name ?? "").toLowerCase().includes(needle));

  const [editing, setEditing] = useState<{ id: string; form: ModelRouteInput; hasKey: boolean } | null>(null);
  const [confirmDel, setConfirmDel] = useState<ModelRoute | null>(null);
  const [testingId, setTestingId] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");

  const openCreate = () => {
    setErr("");
    setEditing({ id: "", form: { ...EMPTY_FORM }, hasKey: false });
  };

  const openEdit = (r: ModelRoute) => {
    setErr("");
    setEditing({
      id: r.id ?? "",
      hasKey: Boolean(r.has_api_key),
      form: {
        name: r.name ?? "",
        display_name: r.display_name ?? "",
        description: r.description ?? "",
        provider: r.provider || "openai",
        model_name: r.model_name ?? "",
        base_url: r.base_url ?? "",
        api_key: "",
        fallback_model: r.fallback_model ?? "",
        is_default: Boolean(r.is_default),
        dry_run: Boolean(r.dry_run),
        status: r.status || "active",
      },
    });
  };

  const save = async () => {
    if (!editing) return;
    setBusy(true);
    setErr("");
    setMsg("");
    const res = editing.id
      ? await api.PUT("/admin/model-routes/{id}", { params: { path: { id: editing.id } }, body: editing.form })
      : await api.POST("/admin/model-routes", { body: editing.form });
    setBusy(false);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setEditing(null);
    setMsg(editing.id ? "模型路由已更新（凭据信封加密存储）" : "模型路由已创建");
    invalidate();
  };

  const testRoute = async (r: ModelRoute) => {
    if (!r.id) return;
    setTestingId(r.id);
    setErr("");
    setMsg("");
    const res = await api.POST("/admin/model-routes/{id}/test", { params: { path: { id: r.id } } });
    setTestingId("");
    if (res.error || !res.data) {
      setErr(errText(res.error));
      return;
    }
    if (res.data.ok) {
      setMsg(`${r.display_name || r.name} 连通正常（${res.data.latency_ms ?? 0}ms）：${res.data.reply || res.data.message}`);
    } else {
      setErr(`${r.display_name || r.name} 测试失败：${res.data.message}`);
    }
  };

  const delRoute = async () => {
    if (!confirmDel?.id) return;
    setBusy(true);
    setErr("");
    const res = await api.DELETE("/admin/model-routes/{id}", { params: { path: { id: confirmDel.id } } });
    setBusy(false);
    setConfirmDel(null);
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setMsg("模型路由已删除");
    invalidate();
  };

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">模型与路由</div>
          <div className="hint" style={{ marginTop: 2 }}>
            统一管理企业模型供应商与路由；API Key 经 AES-256-GCM 信封加密存库，只写不读
          </div>
        </div>
        <div className="page-tools">
          <button type="button" className="btn primary" onClick={openCreate}><Plus size={14} />新增模型路由</button>
        </div>
      </div>

      <div className="toolbar">
        <div className="search">
          <Search size={14} />
          <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索模型名称 / 提供方 / 路由" spellCheck={false} />
        </div>
        <div className="spacer" />
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />

      <div className="list">
        {routesQuery.isLoading ? (
          <div className="empty"><Spinner /></div>
        ) : routes.length === 0 ? (
          <Empty
            icon={<Globe size={28} />}
            title="尚未配置模型路由"
            hint="新增一个模型路由后，成员在创建 Agent 与 Agent Studio 中即可直接选用。"
            action={<button type="button" className="btn primary" onClick={openCreate}>新增模型路由</button>}
          />
        ) : (
          routes.map((r) => (
            <div className="row" key={r.id}>
              <div className="who">
                <span className="ic"><Globe size={15} /></span>
                <div style={{ minWidth: 0 }}>
                  <div className="bar" style={{ gap: 6 }}>
                    <b className="nm">{r.display_name || r.name}</b>
                    <span className="mono tag">{r.route_ref}</span>
                    {r.is_default && <span className="st ok"><i />默认</span>}
                    {r.owner_scope === "org"
                      ? <span className="tag">组织级</span>
                      : <span className="tag">个人 · {r.owner_name || "BYOK"}</span>}
                    {r.dry_run && <span className="st wait"><i />模拟模式</span>}
                    {r.status === "disabled" && <span className="st bad"><i />已停用</span>}
                  </div>
                  <div className="sub">
                    {r.provider} · {r.model_name}
                    {r.base_url ? ` · ${r.base_url}` : ""}
                    {r.has_api_key ? " · Key: ***" : " · 未配置 Key"}
                    {r.updated_at ? ` · 更新于 ${fmtTime(r.updated_at)}` : ""}
                  </div>
                </div>
              </div>
              <div className="acts">
                <button type="button" className="btn sm outline" disabled={testingId === r.id} onClick={() => void testRoute(r)}>
                  {testingId === r.id ? <Spinner /> : <Bolt size={12} />}连通测试
                </button>
                <button type="button" className="btn sm outline" onClick={() => openEdit(r)}>编辑</button>
                {!r.is_default && r.name !== "default-chat" && (
                  <button type="button" className="btn sm danger" onClick={() => setConfirmDel(r)}><Trash size={12} /></button>
                )}
              </div>
            </div>
          ))
        )}
      </div>

      {editing && (
        <Modal
          title={editing.id ? "编辑模型路由" : "新增模型路由"}
          onClose={() => setEditing(null)}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setEditing(null)}>取消</button>
              <button type="button" className="btn primary" disabled={busy} onClick={() => void save()}>
                {busy ? <Spinner /> : <Check size={13} />}保存路由
              </button>
            </>
          }
        >
          <div className="editor">
            <label>路由标识 <Req /></label>
            <input className="inp mono" value={editing.form.name ?? ""} disabled={editing.form.name === "default-chat" && Boolean(editing.id)}
              onChange={(e) => setEditing((s) => s ? { ...s, form: { ...s.form, name: e.target.value } } : s)}
              placeholder="例如：deepseek-chat / fast-mini（生成 route:xxx）" />

            <label>展示名称</label>
            <input className="inp" value={editing.form.display_name ?? ""}
              onChange={(e) => setEditing((s) => s ? { ...s, form: { ...s.form, display_name: e.target.value } } : s)}
              placeholder="例如：DeepSeek 对话旗舰" />

            <label>供应商预设</label>
            <select className="inp" value={editing.form.provider ?? "openai"}
              onChange={(e) => {
                const pv = e.target.value;
                const preset = PROVIDER_PRESETS[pv];
                setEditing((s) => s ? {
                  ...s,
                  form: {
                    ...s.form,
                    provider: pv,
                    base_url: preset?.baseURL || s.form.base_url,
                    model_name: preset?.model || s.form.model_name,
                    dry_run: pv === "stub" ? true : s.form.dry_run,
                  },
                } : s);
              }}>
              {Object.entries(PROVIDER_PRESETS).map(([k, v]) => <option key={k} value={k}>{v.label}</option>)}
            </select>

            <label>模型名 <Req /></label>
            <input className="inp mono" value={editing.form.model_name ?? ""}
              onChange={(e) => setEditing((s) => s ? { ...s, form: { ...s.form, model_name: e.target.value } } : s)}
              placeholder="例如：deepseek-chat / gpt-4o-mini / qwen-plus" />

            <label>Base URL</label>
            <input className="inp mono" value={editing.form.base_url ?? ""}
              onChange={(e) => setEditing((s) => s ? { ...s, form: { ...s.form, base_url: e.target.value } } : s)}
              placeholder="https://api.deepseek.com/v1" />

            <label>API Key</label>
            <input type="password" className="inp mono" value={editing.form.api_key ?? ""}
              onChange={(e) => setEditing((s) => s ? { ...s, form: { ...s.form, api_key: e.target.value } } : s)}
              placeholder={editing.hasKey ? "已加密保存（留空保持原 Key 不变）" : "sk-...（信封加密存库，绝不明文返回）"} />

            <label>运行模式</label>
            <Switch on={Boolean(editing.form.dry_run)}
              onToggle={() => setEditing((s) => s ? { ...s, form: { ...s.form, dry_run: !s.form.dry_run } } : s)}
              label="离线模拟模式（不调用外部 API，适合本地演示与测试）" />

            <label>路由状态</label>
            <select className="inp" value={editing.form.status ?? "active"}
              onChange={(e) => setEditing((s) => s ? { ...s, form: { ...s.form, status: e.target.value } } : s)}>
              <option value="active">启用（成员可选）</option>
              <option value="disabled">停用（禁止新建选用与运行）</option>
            </select>

            <label>说明</label>
            <input className="inp" value={editing.form.description ?? ""}
              onChange={(e) => setEditing((s) => s ? { ...s, form: { ...s.form, description: e.target.value } } : s)}
              placeholder="选填：适用场景或成本说明" />
          </div>
        </Modal>
      )}

      {confirmDel && (
        <ConfirmModal
          title={`删除模型路由「${confirmDel.display_name || confirmDel.name}」？`}
          body="删除后已绑定该路由的 Agent 将自动回退到默认配置，加密凭据一并清除。"
          confirmText="确认删除"
          danger
          onCancel={() => setConfirmDel(null)}
          onConfirm={() => void delRoute()}
        />
      )}
    </>
  );
}
