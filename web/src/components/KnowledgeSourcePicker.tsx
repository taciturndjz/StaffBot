import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { Doc, Plug, Plus, Trash } from "../ui/icons";
import { ErrBar, Spinner } from "../ui/kit";

type KnowledgeSource = components["schemas"]["KnowledgeSource"];

/**
 * 知识库接入面板：输出干净的 `sourceIds`（直接填 AgentSpec.knowledge.source_ids）。
 *
 * 三种入口共用同一条后端链路（切片 + 向量 + ACL）：
 *   ① 已有知识源勾选  ② 飞书链接批量导入  ③ 手动正文/上传 .md/.txt
 * 已废弃：把纯文本塞进 DSL 正文（脱离 ACL，改一次要重发版）；飞书个人 OAuth 浏览。
 */
export function KnowledgeSourcePicker({
  value,
  onChange,
  disabled,
}: {
  value: string[];
  onChange: (ids: string[]) => void;
  disabled?: boolean;
}) {
  const sources = useQuery({
    queryKey: ["knowledge", "sources"],
    queryFn: async () => unwrap(await api.GET("/knowledge/sources")),
  });

  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [note, setNote] = useState("");
  const [batch, setBatch] = useState("");
  const [title, setTitle] = useState("");
  const [text, setText] = useState("");
  const fileRef = useRef<HTMLInputElement | null>(null);

  const all: KnowledgeSource[] = sources.data ?? [];
  const attached = all.filter((s) => value.includes(s.id));
  const free = all.filter((s) => !value.includes(s.id));

  const attach = (ids: string[]) => {
    const add = ids.filter((id) => id && !value.includes(id));
    if (add.length === 0) return;
    onChange([...value, ...add]);
  };

  const createManual = async (name: string, body: string) => {
    setBusy("manual");
    setErr("");
    setNote("");
    const res = await api.POST("/knowledge/sources/text", { body: { title: name, markdown: body } });
    setBusy("");
    if (res.error || !res.data?.id) {
      setErr(errText(res.error));
      return;
    }
    attach([res.data.id]);
    setTitle("");
    setText("");
    setNote(`已建成知识源「${res.data.title || name}」并挂到该 Agent`);
    void sources.refetch();
  };

  const importFile = async (file: File | undefined) => {
    if (!file) return;
    if (file.size > 1024 * 1024) {
      setErr("单个文件不超过 1 MB（纯文本 .txt / .md / .csv）");
      return;
    }
    await createManual(file.name.replace(/\.[^.]+$/, ""), await file.text());
  };

  const addBatch = async () => {
    const urls = batch.split(/\r?\n+/).map((x) => x.trim()).filter(Boolean);
    if (urls.length === 0) return;
    setBusy("batch");
    setErr("");
    setNote("");
    const res = await api.POST("/knowledge/sources/batch", { body: { urls } });
    setBusy("");
    if (res.error) {
      setErr(errText(res.error));
      return;
    }
    setBatch("");
    attach((res.data?.items ?? []).map((s) => s.id ?? ""));
    const failed = res.data?.failed ?? [];
    const okCount = res.data?.items?.length ?? 0;
    // 部分成功是「有提示的成功」，不是失败：失败条目单独写清，不污染红色错误条。
    setNote(failed.length > 0
      ? `已接入 ${okCount} 篇；${failed.length} 篇失败：${failed.map((f) => f.message).slice(0, 2).join("；")}`
      : `已接入 ${okCount} 篇飞书文档`);
    void sources.refetch();
  };

  const sync = async (id: string) => {
    setBusy(id);
    setErr("");
    const res = await api.POST("/knowledge/sources/{id}/sync", { params: { path: { id } } });
    setBusy("");
    if (res.error) setErr(errText(res.error));
    else setNote("已重新同步该知识源");
    void sources.refetch();
  };

  return (
    <div className="stack" style={{ gap: 10 }}>
      {attached.length > 0 && (
        <div className="kb-list">
          {attached.map((s) => (
            <div key={s.id} className="kb-item">
              <span className="kb-ic"><Doc size={13} /></span>
              <span className="kb-main">
                <b>
                  {s.title || s.target}
                  {s.provider === "feishu" ? <span className="tag" style={{ marginLeft: 6 }}>飞书</span> : <span className="tag" style={{ marginLeft: 6 }}>手动</span>}
                </b>
                <span className="hint">
                  {(s.chars ?? 0).toLocaleString()} 字 · {(s.chunks ?? 0)} 个切片 · 向量检索（按提问取最相关片段）
                  {s.status !== "ok" ? ` · ${s.status}` : ""}
                </span>
              </span>
              {s.provider === "feishu" && (
                <button type="button" className="btn sm outline" disabled={disabled || busy !== ""} onClick={() => void sync(s.id ?? "")}>
                  {busy === s.id ? <Spinner /> : null}重新同步
                </button>
              )}
              <button type="button" className="btn sm outline" disabled={disabled}
                onClick={() => onChange(value.filter((x) => x !== s.id))}>
                <Trash size={12} />移除
              </button>
            </div>
          ))}
        </div>
      )}

      {free.length > 0 && (
        <div className="kb-pick">
          <div className="bar">
            <span className="hint">已同步过的知识源（点选挂载）：</span>
            <button type="button" className="btn sm outline left" disabled={disabled}
              onClick={() => attach(free.map((f) => f.id ?? ""))}>
              全部挂载
            </button>
          </div>
          <div className="pill-row">
            {free.map((s) => (
              <button key={s.id} type="button" className="tag" disabled={disabled}
                title={s.status === "ok" ? "点击挂载" : `状态：${s.status}`}
                onClick={() => attach([s.id ?? ""])}>
                <Plug size={11} />{s.title || s.target} · {s.chars ?? 0} 字
              </button>
            ))}
          </div>
        </div>
      )}

      <div className="kb-feishu">
        <div className="field-stack" style={{ flex: 1 }}>
          <label>粘贴飞书文档链接（/docx/ 或 /wiki/，可多行批量）</label>
          <textarea className="inp" rows={2} value={batch} onChange={(e) => setBatch(e.target.value)}
            placeholder={"https://xxx.feishu.cn/docx/AbCdEf123\nhttps://xxx.feishu.cn/wiki/Wk0987"} />
        </div>
        <button type="button" className="btn outline" disabled={disabled || !batch.trim() || busy !== ""}
          onClick={() => void addBatch()}>
          {busy === "batch" ? <Spinner /> : <Plug size={13} />}批量同步并接入
        </button>
      </div>

      <div className="kb-add">
        <div className="field-stack">
          <label>手动资料（.md / .txt / 直接粘贴）</label>
          <input className="inp" value={title} onChange={(e) => setTitle(e.target.value)} placeholder="资料名称，例如：差旅报销制度 v3" />
          <textarea className="inp" rows={3} value={text} onChange={(e) => setText(e.target.value)}
            placeholder={"粘贴制度原文、SOP 步骤或 FAQ。\n系统会自动完成文档切片、向量化与权限绑定，并挂载到该 Agent。"} />
        </div>
        <div className="bar">
          <input ref={fileRef} type="file" accept=".txt,.md,.csv,.json" style={{ display: "none" }}
            onChange={(e) => { void importFile(e.target.files?.[0]); e.target.value = ""; }} />
          <button type="button" className="btn outline sm" disabled={disabled} onClick={() => fileRef.current?.click()}>
            <Plus size={12} />上传 .txt / .md
          </button>
          <button type="button" className="btn primary sm" disabled={disabled || !text.trim() || busy !== ""}
            onClick={() => void createManual(title, text)}>
            {busy === "manual" ? <Spinner /> : null}建成知识源并挂载
          </button>
        </div>
      </div>

      <ErrBar text={err} onClose={() => setErr("")} />
      <ErrBar text={note} ok onClose={() => setNote("")} />
    </div>
  );
}
