import { useState } from "react";
import { api, errText } from "../api/client";
import { qk } from "../api/queries";
import type { components } from "../api/schema";
import { useQueryClient } from "@tanstack/react-query";
import { Check, Globe, Plus } from "../ui/icons";
import { ErrBar, Modal, Req, Spinner } from "../ui/kit";

type ModelRoute = components["schemas"]["ModelRoute"];
type ModelRouteInput = components["schemas"]["ModelRouteInput"];

/** 个人 BYOK 的供应商预设：选一个就带出 base_url + 默认模型，用户只填 Key。 */
export const BYOK_PRESETS: Record<string, { label: string; baseURL: string; model: string }> = {
  deepseek: { label: "DeepSeek", baseURL: "https://api.deepseek.com/v1", model: "deepseek-chat" },
  openai: { label: "OpenAI", baseURL: "https://api.openai.com/v1", model: "gpt-4o-mini" },
  qwen: { label: "通义千问 (DashScope)", baseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", model: "qwen-plus" },
  doubao: { label: "豆包 / 火山方舟", baseURL: "https://ark.cn-beijing.volces.com/api/v3", model: "doubao-1-5-pro-32k" },
  custom: { label: "自定义 OpenAI 兼容网关", baseURL: "", model: "" },
};

/**
 * 模型选择器：只列「我能用」的路由，并就地提供「＋ 添加我的模型」（BYOK）。
 * 不可用项（管理员收回了权限）保留在下拉里但 disabled —— 选项突然消失比置灰更让人困惑。
 */
export function ModelRouteSelect({
  value, onChange, routes, onSaved, compact,
}: {
  value: string;
  onChange: (ref: string) => void;
  routes: ModelRoute[];
  onSaved?: () => void;
  compact?: boolean;
}) {
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [form, setForm] = useState<ModelRouteInput>({
    name: "", display_name: "", provider: "deepseek", model_name: "deepseek-chat",
    base_url: "https://api.deepseek.com/v1", api_key: "", dry_run: false, status: "active",
  });

  const preset = BYOK_PRESETS[form.provider ?? "deepseek"] ?? BYOK_PRESETS.custom;

  const save = async () => {
    setBusy(true);
    setErr("");
    const res = await api.POST("/models/routes", {
      body: { ...form, dry_run: false, status: "active" },
    });
    setBusy(false);
    if (res.error || !res.data) {
      setErr(errText(res.error));
      return;
    }
    await qc.invalidateQueries({ queryKey: qk.modelRoutes });
    if (res.data.route_ref) onChange(res.data.route_ref);
    setOpen(false);
    setForm((f) => ({ ...f, name: "", display_name: "", api_key: "" }));
    onSaved?.();
  };

  return (
    <div className="model-pick">
      <select className="inp" value={value} onChange={(e) => onChange(e.target.value)}>
        {routes.map((r) => (
          <option key={r.route_ref} value={r.route_ref} disabled={r.usable === false}>
            {r.display_name || r.name} · {r.model_name}
            {r.owner_scope === "mine" ? "（我的）" : r.owner_scope === "org" ? "（组织）" : ""}
            {r.dry_run ? "（模拟）" : ""}
            {r.usable === false ? "（无使用权）" : ""}
          </option>
        ))}
        {routes.length === 0 && <option value="route:default-chat">默认对话模型</option>}
      </select>
      <button type="button" className={compact ? "btn sm outline" : "btn outline"} onClick={() => setOpen(true)}>
        <Plus size={12} />我的模型
      </button>

      {open && (
        <Modal
          title="添加我的模型"
          onClose={() => setOpen(false)}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setOpen(false)}>取消</button>
              <button type="button" className="btn primary" disabled={busy} onClick={() => void save()}>
                {busy ? <Spinner /> : <Check size={13} />}保存并选用
              </button>
            </>
          }
        >
          <div className="stack" style={{ gap: 10 }}>
            <ErrBar text={err} onClose={() => setErr("")} />
            <div className="hint">
              接入你自己的 API Key 运行 Agent。密钥加密保存、只写不读；该模型仅归属你本人，不会出现在他人的选择列表中。
            </div>
            <div className="editor">
              <label>供应商</label>
              <select className="inp" value={form.provider ?? ""} onChange={(e) => {
                const p = BYOK_PRESETS[e.target.value];
                setForm((f) => ({ ...f, provider: e.target.value, base_url: p.baseURL, model_name: p.model || f.model_name }));
              }}>
                {Object.entries(BYOK_PRESETS).map(([k, v]) => <option key={k} value={k}>{v.label}</option>)}
              </select>

              <label>显示名称</label>
              <input className="inp" value={form.display_name ?? ""} placeholder="例如：我的 DeepSeek"
                onChange={(e) => setForm((f) => ({ ...f, display_name: e.target.value }))} />

              <label>Base URL <Req /></label>
              <input className="inp mono" value={form.base_url ?? ""} placeholder="https://api.deepseek.com/v1"
                onChange={(e) => setForm((f) => ({ ...f, base_url: e.target.value }))} />

              <label>模型名称 <Req /></label>
              <input className="inp mono" value={form.model_name ?? ""} placeholder={preset.model || "deepseek-chat"}
                onChange={(e) => setForm((f) => ({ ...f, model_name: e.target.value }))} />

              <label>API Key <Req /></label>
              <input className="inp mono" type="password" value={form.api_key ?? ""} placeholder="sk-…"
                onChange={(e) => setForm((f) => ({ ...f, api_key: e.target.value }))} />
            </div>
            <div className="hint">保存后可在同一位置「连通测试」；停用或删除随时生效。</div>
          </div>
        </Modal>
      )}
    </div>
  );
}

export function ProviderIcon() {
  return <Globe size={14} />;
}
