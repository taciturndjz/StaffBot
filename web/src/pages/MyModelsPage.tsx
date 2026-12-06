import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { Bolt, Check, Globe, Plus, Trash } from "../ui/icons";
import { ConfirmModal, Empty, ErrBar, Modal, Req, Spinner, Status } from "../ui/kit";

type Route = components["schemas"]["ModelRoute"];
type Input = components["schemas"]["ModelRouteInput"];

const PRESETS: Record<string, { label: string; baseURL: string; model: string }> = {
  deepseek: { label: "DeepSeek", baseURL: "https://api.deepseek.com/v1", model: "deepseek-chat" },
  openai: { label: "OpenAI", baseURL: "https://api.openai.com/v1", model: "gpt-4o-mini" },
  qwen: { label: "通义千问 (DashScope)", baseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", model: "qwen-plus" },
  doubao: { label: "豆包 / 火山方舟", baseURL: "https://ark.cn-beijing.volces.com/api/v3", model: "doubao-1-5-pro-32k" },
  custom: { label: "自定义 OpenAI 兼容网关", baseURL: "", model: "" },
};

const EMPTY: Input = { name: "", display_name: "", provider: "deepseek", model_name: "deepseek-chat",
  base_url: "https://api.deepseek.com/v1", api_key: "", dry_run: false, status: "active" };

/** 我的模型（BYOK）：成员自己的 API 供应商，只在本人下拉里出现；Key 只写不读。 */
export function MyModelsPage() {
  const q = useQuery({ queryKey: qk.modelRoutes, queryFn: async () => unwrap(await api.GET("/models/routes")) });
  const mine = (q.data ?? []).filter((r) => r.owner_scope === "mine");
  const org = (q.data ?? []).filter((r) => r.owner_scope === "org");

  const [editing, setEditing] = useState<{ id: string; form: Input } | null>(null);
  const [confirmDel, setConfirmDel] = useState<Route | null>(null);
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [msg, setMsg] = useState("");

  const preset = PRESETS[editing?.form.provider ?? "deepseek"] ?? PRESETS.custom;

  const save = async () => {
    if (!editing) return;
    setBusy("save"); setErr(""); setMsg("");
    const res = editing.id
      ? await api.PUT("/models/routes/{id}", { params: { path: { id: editing.id } }, body: editing.form })
      : await api.POST("/models/routes", { body: editing.form });
    setBusy("");
    if (res.error) { setErr(errText(res.error)); return; }
    setEditing(null);
    setMsg("已保存；创建 Agent 时即可在模型下拉里选到它");
    void q.refetch();
  };

  const test = async (r: Route) => {
    setBusy(r.id ?? ""); setErr(""); setMsg("");
    const res = await api.POST("/models/routes/{id}/test", { params: { path: { id: r.id ?? "" } } });
    setBusy("");
    if (res.error || !res.data) { setErr(errText(res.error)); return; }
    const d = res.data as { ok?: boolean; latency_ms?: number; reply?: string; message?: string };
    if (d.ok) setMsg(`${r.display_name || r.name} 连通正常（${d.latency_ms ?? 0}ms）：${d.reply || d.message || ""}`);
    else setErr(`${r.display_name || r.name} 测试失败：${d.message}`);
  };

  const del = async () => {
    if (!confirmDel?.id) return;
    setBusy(confirmDel.id);
    const res = await api.DELETE("/models/routes/{id}", { params: { path: { id: confirmDel.id } } });
    setBusy(""); setConfirmDel(null);
    if (res.error) { setErr(errText(res.error)); return; }
    setMsg("已删除");
    void q.refetch();
  };

  return (
    <>
      <div className="page-head">
        <div>
          <div className="h1">我的模型</div>
          <div className="hint" style={{ marginTop: 2 }}>
            接入你自己的模型 API Key；密钥加密保存、只写不读，且仅出现在你个人的模型选择列表中
          </div>
        </div>
        <div className="page-tools">
          <button type="button" className="btn primary" onClick={() => setEditing({ id: "", form: { ...EMPTY } })}>
            <Plus size={14} />添加我的模型
          </button>
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={msg} ok onClose={() => setMsg("")} />

      <div className="list">
        {q.isLoading ? (
          <div className="empty"><Spinner /></div>
        ) : mine.length === 0 ? (
          <Empty icon={<Globe size={26} />} title="还没有自己的模型"
            hint="接入 DeepSeek / OpenAI / 通义千问 等任意 OpenAI 兼容服务；保存后创建 Agent 时可直接选用。"
            action={<button type="button" className="btn primary" onClick={() => setEditing({ id: "", form: { ...EMPTY } })}>添加我的模型</button>} />
        ) : (
          mine.map((r) => (
            <div className="row" key={r.id}>
              <div className="who">
                <span className="ic"><Globe size={15} /></span>
                <div style={{ minWidth: 0 }}>
                  <div className="bar" style={{ gap: 6 }}>
                    <b className="nm">{r.display_name || r.name}</b>
                    <span className="mono tag">{r.model_name}</span>
                    {r.has_api_key ? <span className="tag">Key: ***</span> : <span className="st bad"><i />未配置 Key</span>}
                    <Status value={r.status === "disabled" ? "disabled" : "active"} />
                  </div>
                  <div className="sub">{r.provider} · {r.base_url} · 仅在你的下拉里出现</div>
                </div>
              </div>
              <div className="acts">
                <button type="button" className="btn sm outline" disabled={busy === r.id} onClick={() => void test(r)}>
                  {busy === r.id ? <Spinner /> : <Bolt size={12} />}连通测试
                </button>
                <button type="button" className="btn sm outline" onClick={() => setEditing({
                  id: r.id ?? "",
                  form: { name: r.name ?? "", display_name: r.display_name ?? "", provider: r.provider || "deepseek",
                    model_name: r.model_name ?? "", base_url: r.base_url ?? "", api_key: "",
                    dry_run: false, status: r.status || "active" },
                })}>编辑</button>
                <button type="button" className="btn sm danger" onClick={() => setConfirmDel(r)}><Trash size={12} /></button>
              </div>
            </div>
          ))
        )}
      </div>

      {org.length > 0 && (
        <div className="card" style={{ marginTop: 12 }}>
          <div className="card-h"><b>组织可用模型</b><span className="right hint">由企业管理员配置使用范围；无权使用的会置灰</span></div>
          <div className="card-b">
            {org.map((r) => (
              <div className="kv" key={r.id}>
                <span>{r.display_name || r.name}{r.usable === false ? "（无使用权）" : ""}</span>
                <b className="mono">{r.model_name}</b>
              </div>
            ))}
          </div>
        </div>
      )}

      {editing && (
        <Modal title={editing.id ? "编辑我的模型" : "添加我的模型"} width={560} onClose={() => setEditing(null)}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setEditing(null)}>取消</button>
              <button type="button" className="btn primary" disabled={busy === "save"} onClick={() => void save()}>
                {busy === "save" ? <Spinner /> : <Check size={13} />}保存
              </button>
            </>
          }
        >
          <div className="stack" style={{ gap: 10 }}>
            <ErrBar text={err} onClose={() => setErr("")} />
            <div className="editor">
              <label>供应商</label>
              <select className="inp" value={editing.form.provider ?? ""} onChange={(e) => {
                const p = PRESETS[e.target.value];
                setEditing({ ...editing, form: { ...editing.form, provider: e.target.value, base_url: p.baseURL, model_name: p.model || editing.form.model_name } });
              }}>
                {Object.entries(PRESETS).map(([k, v]) => <option key={k} value={k}>{v.label}</option>)}
              </select>
              <label>显示名称</label>
              <input className="inp" value={editing.form.display_name ?? ""} placeholder="例如：我的 DeepSeek"
                onChange={(e) => setEditing({ ...editing, form: { ...editing.form, display_name: e.target.value } })} />
              <label>Base URL <Req /></label>
              <input className="inp mono" value={editing.form.base_url ?? ""} placeholder={preset.baseURL || "https://…/v1"}
                onChange={(e) => setEditing({ ...editing, form: { ...editing.form, base_url: e.target.value } })} />
              <label>模型名称 <Req /></label>
              <input className="inp mono" value={editing.form.model_name ?? ""} placeholder={preset.model || "deepseek-chat"}
                onChange={(e) => setEditing({ ...editing, form: { ...editing.form, model_name: e.target.value } })} />
              <label>API Key {editing.id ? "" : <Req />}</label>
              <input className="inp mono" type="password" value={editing.form.api_key ?? ""}
                placeholder={editing.id ? "留空 = 不修改" : "sk-…"}
                onChange={(e) => setEditing({ ...editing, form: { ...editing.form, api_key: e.target.value } })} />
            </div>
            <div className="hint">保存后可在「创建 Agent → 模型与记忆」里选择；停用/删除随时生效。</div>
          </div>
        </Modal>
      )}

      {confirmDel && (
        <ConfirmModal title="删除我的模型" danger
          warning={<span>删除后引用它的 Agent 会回退到默认模型；已发布 Agent 请先改配置再删。</span>}
          body={<span><b>{confirmDel.display_name || confirmDel.name}</b>（{confirmDel.model_name}）</span>}
          confirmText="删除" onCancel={() => setConfirmDel(null)} onConfirm={() => void del()} />
      )}
    </>
  );
}
