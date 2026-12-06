import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText, getToken } from "../api/client";
import { unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { showAlert } from "../ui/alert";
import { Avatar } from "../ui/avatar";
import { ChevronDown, Pencil, Paperclip, Plus, Send, Trash } from "../ui/icons";
import { AskUserCard } from "./AskUserCard";
import { HitlFormCard } from "./HitlFormCard";
import { questionsOf, type AskQuestion } from "../lib/askUser";
import { buildTrace } from "../lib/runSteps";
import { answeredRounds, latestUnansweredTask, pickPending } from "../lib/pending";
import { describeStatus, humanElapsed, type PendingKind } from "../lib/status";
import { parseFormSchema, type FormSchema } from "../lib/hitlForm";
import { RunTracePanel } from "./RunTracePanel";
import { ConfirmModal, ErrBar, Modal, Spinner, fmtTime } from "../ui/kit";
import { Md } from "../ui/markdown";
import { PERMISSION_MODES, modeOf, type PermissionMode } from "./PermissionModePicker";

type Run = components["schemas"]["Run"];

type Turn = {
  id: string;
  userText: string;
  run: Run;
  latencyMs: number;
};

type Conv = {
  id: string;
  /** 服务端记忆按 conversation_key 隔离；sid 决定这段记忆属于哪个会话。 */
  sid: string;
  title: string;
  updatedAt: string;
  turns: Turn[];
  /** 本会话临时选用的模型路由（空=跟随 Agent 设定）；只覆盖本会话的 run。 */
  modelRoute?: string;
};

/** 运行中每秒重渲染一次：状态文案里的「正在工作 · 3 分 12 秒」要真的在走。 */
function useNow(active: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, [active]);
  return now;
}

function firstLine(s: string): string {
  const line = (s.split("\n")[0] ?? "").trim();
  return line.length > 120 ? line.slice(0, 120) + "…" : line;
}

function answerOf(run: Run): string {
  const out = run.outputs ?? {};
  const a = out["answer"];
  if (typeof a === "string" && a.trim()) return a;
  const parts: string[] = [];
  for (const e of run.events ?? []) {
    if (e.type === "run.node.delta") {
      // 思维链不能算回答：混进来就是把模型的草稿当结论投递出去。
      if ((e.data ?? {})["kind"] === "reasoning") continue;
      const d = (e.data ?? {})["delta"];
      if (typeof d === "string") parts.push(d);
    }
  }
  if (parts.length > 0) return parts.join("");
  const keys = Object.keys(out);
  return keys.length ? JSON.stringify(out, null, 2) : "";
}

/** pendingForm 取出挂起中的表单（非 form_input 返回 null）。 */
function pendingForm(run: Run): { taskID: string; schema: FormSchema } | null {
  // 从后往前：同一 run 可能挂起过多次（多轮追问/表单），只有**最后一条**才是当前待办。
  // 从前往后会拿到已作答的旧 task_id，提交必然 DUPLICATE ——「点了没反应」就是这么来的。
  const evs = (run.events ?? []).slice().reverse();
  for (const e of evs) {
    if (e.type !== "run.approval.required") continue;
    const d = e.data ?? {};
    if (d["interaction_kind"] !== "form_input") continue;
    const taskID = typeof d["task_id"] === "string" ? d["task_id"] : "";
    const schema = parseFormSchema(d["payload"]);
    if (taskID && schema) return { taskID, schema };
    return null;
  }
  return null;
}

function pendingAsk(run: Run): { taskID: string; questions: AskQuestion[] } | null {
  const evs = (run.events ?? []).slice().reverse();
  for (const e of evs) {
    if (e.type !== "run.approval.required") continue;
    const d = e.data ?? {};
    if (d["interaction_kind"] !== "ask_user") continue;
    const taskID = typeof d["task_id"] === "string" ? d["task_id"] : "";
    const questions = questionsOf(d);
    if (taskID && questions.length > 0) return { taskID, questions };
    return null;
  }
  return null;
}

function pendingTask(run: Run): string {
  const evs = (run.events ?? []).slice().reverse();
  for (const e of evs) {
    if (e.type === "run.approval.required") {
      const t = (e.data ?? {})["task_id"];
      if (typeof t === "string") return t;
    }
  }
  return "";
}

function memoryMeta(run: Run): { historyTurns: number; compacted: boolean; compactedTurns: number } | null {
  for (const e of run.events ?? []) {
    if (e.type === "run.memory.applied") {
      const d = e.data ?? {};
      return {
        historyTurns: Number(d["history_turns"] ?? 0),
        compacted: Boolean(d["compacted"]),
        compactedTurns: Number(d["compacted_turns"] ?? 0),
      };
    }
  }
  return null;
}

function newConv(): Conv {
  return {
    id: `c_${Math.random().toString(36).slice(2, 9)}`,
    sid: `s_${Math.random().toString(36).slice(2, 8)}`,
    title: "新会话",
    updatedAt: new Date().toISOString(),
    turns: [],
  };
}

function titleFrom(text: string): string {
  return text.replace(/\s+/g, " ").trim().slice(0, 18) || "新会话";
}

/** 会话只存在本机（localStorage）；服务端记忆仍按 sid 隔离，清空本地不影响运行记录。 */
function loadConvs(key?: string): Conv[] {
  if (key) {
    try {
      const raw = localStorage.getItem(key);
      const list = raw ? (JSON.parse(raw) as Conv[]) : [];
      if (Array.isArray(list) && list.length > 0) {
        return list
          .filter((c) => c && typeof c.id === "string" && typeof c.sid === "string")
          .map((c) => ({ ...newConv(), ...c, turns: Array.isArray(c.turns) ? c.turns : [] }));
      }
    } catch {
      // 坏数据按空处理，重新开一个会话
    }
  }
  return [newConv()];
}

export function Playground({
  agentId,
  agentName,
  avatar,
  openingStatement,
  suggestedQuestions = [],
  draftBadge = false,
  title = "实时调试",
  ensureAgentId,
  convStoreKey,
  modeSwitch,
}: {
  agentId?: string;
  agentName?: string;
  avatar?: string;
  openingStatement?: string;
  suggestedQuestions?: string[];
  draftBadge?: boolean;
  /** 面板标题：Studio 里是「实时调试」，详情页的使用态是「试聊」。 */
  title?: string;
  ensureAgentId?: () => Promise<string | null>;
  /** 传入后启用会话列表（新建 / 切换 / 重命名 / 删除），按 key 存本机。 */
  convStoreKey?: string;
  /** 传入后在面板头显示我的权限模式快捷切换。 */
  modeSwitch?: boolean;
}) {
  const [convos, setConvos] = useState<Conv[]>(() => loadConvs(convStoreKey));
  const [activeId, setActiveId] = useState(() => {
    const saved = convStoreKey ? localStorage.getItem(`${convStoreKey}.active`) : "";
    return convos.find((c) => c.id === saved)?.id ?? convos[0].id;
  });
  const [convOpen, setConvOpen] = useState(false);
  const [renameFor, setRenameFor] = useState<Conv | null>(null);
  const [renameText, setRenameText] = useState("");
  const [delFor, setDelFor] = useState<Conv | null>(null);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // E1：待发附件（object_key 已落对象存储）+ 最近一次产物。
  const [attach, setAttach] = useState<{ object_key: string; filename: string; size_bytes?: number }[]>([]);
  const [uploading, setUploading] = useState(false);
  // F1：运行中纠偏（按 run 记已插话清单，run.agent.steered 到达即标「已采纳」）。
  const [steering, setSteering] = useState(false);
  // F2：轨迹视图（默认对话；按 run 查看 trace）。
  const [traceFor, setTraceFor] = useState<string | null>(null);
  const [steers, setSteers] = useState<Record<string, { id: string; text: string; depth: number; adopted: boolean }[]>>({});


  const active = convos.find((c) => c.id === activeId) ?? convos[0];
  const turns = active.turns;
  // 运行中才允许插话：非 running 时主按钮保持「发送」（避免把新问题当纠偏发不出去）。
  const lastRun = turns.length > 0 ? turns[turns.length - 1].run : null;
  const runningRun = lastRun && ["queued", "running", "cancelling"].includes(lastRun.status ?? "") ? lastRun : null;
  // 任一运行在跑就每秒刷新：状态灯与「工作了 X」都要实时走。
  const now = useNow(turns.some((t) => ["queued", "running", "cancelling"].includes(t.run.status ?? "")));

  // 自动贴底：新轮次、状态推进、结果/失败块落地时都滚到最新一条。
  // 不跟随就不算聊天窗 —— 用户看不到自己刚问的那轮，只能手动找滚动条。
  const bodyRef = useRef<HTMLDivElement>(null);
  // 依赖里带答案长度：答案逐步落地时也持续贴底（只看 status 会在同一状态下停住）。
  const scrollKey = `${turns.length}:${lastRun?.status ?? ""}:${lastRun ? answerOf(lastRun).length : 0}`;
  useEffect(() => {
    const el = bodyRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [scrollKey, activeId]);

  useEffect(() => {
    if (!convStoreKey) return;
    try {
      localStorage.setItem(`${convStoreKey}.active`, activeId);
      // 只存问答文本与状态：运行事件很大，回放价值低，不占本机配额。
      const slim = convos.slice(0, 20).map((c) => ({
        ...c,
        turns: c.turns.slice(-50).map((t) => ({
          id: t.id,
          userText: t.userText,
          latencyMs: t.latencyMs,
          run: { id: t.run.id, status: t.run.status, outputs: { answer: answerOf(t.run) } },
        })),
      }));
      localStorage.setItem(convStoreKey, JSON.stringify(slim));
    } catch {
      // 配额满时放弃持久化：试聊记录不是权威数据
    }
  }, [convos, activeId, convStoreKey]);

  // E1：上传附件到对象存储（≤20MB 由后端兜），拿到 object_key 供发送时引用。
  const uploadFiles = async (files: FileList | null) => {
    if (!files || files.length === 0) return;
    setUploading(true);
    setError("");
    for (const f of Array.from(files).slice(0, 5)) {
      const form = new FormData();
      form.append("file", f);
      const res = await fetch("/api/console/v1/workspaces/upload", {
        method: "POST",
        headers: getToken() ? { Authorization: `Bearer ${getToken()}` } : {},
        body: form,
      });
      if (!res.ok) {
        setError(`上传 ${f.name} 失败：${await res.text()}`);
        continue;
      }
      const ref = (await res.json()) as { object_key: string; filename: string; size_bytes?: number };
      setAttach((prev) => [...prev, ref].slice(0, 5));
    }
    setUploading(false);
  };

  // 待办的**权威来源**是服务端 pending 列表（status=pending 且只有一条有效），
  // 不是事件流：事件里同一 run 会留下历次已作答的 approval.required，
  // 取错就会一直提交旧 task_id → 后端 DUPLICATE → 界面看起来「点了没反应」。
  // 可切换的模型路由（只列我有权限用的；simulate 提交时服务端会再校验一次）。
  const routesQ = useQuery({
    queryKey: ["modelRoutes"],
    enabled: Boolean(agentId) && convOpen === false,
    queryFn: async () => {
      const res = await api.GET("/models/routes");
      return res.error ? [] : (res.data ?? []);
    },
  });
  const [modelOpen, setModelOpen] = useState(false);
  const pickedRoute = (routesQ.data ?? []).find((r) => r.route_ref === active.modelRoute);

  const pendingQ = useQuery({
    queryKey: ["pendingInteractions"],
    enabled: Boolean(agentId) && turns.some((t) => t.run.status === "paused"),
    refetchInterval: 3000,
    queryFn: async () => {
      const res = await api.GET("/runs/pending-approvals");
      return res.error ? [] : (res.data ?? []);
    },
  });
  // 优先服务端待办（管理员可见）；普通成员拿不到列表（403）时退回事件流的“未作答”判定。
  const pendingOf = (runId?: string) => pickPending(pendingQ.data, runId);

  // 回填事件：localStorage 与服务端回放都只留了答案文本，思维链/执行轨迹必须按 run_id 回查。
  // 少了这一步，一刷新页面「思考过程」「执行了 N 步」就整段消失（不是模型没想，是没数据）。
  const backfilled = useRef<Set<string>>(new Set());
  useEffect(() => {
    if (!agentId) return;
    const missing = turns.filter((t) => !t.run.events && t.run.id && !backfilled.current.has(t.run.id)).slice(-5);
    if (missing.length === 0) return;
    let cancelled = false;
    void (async () => {
      const patch: Record<string, Run["events"]> = {};
      for (const t of missing) {
        const id = t.run.id as string;
        backfilled.current.add(id);
        const res = await api.GET("/runs/{id}", { params: { path: { id } } });
        if (res.error || !res.data?.events) continue;
        patch[id] = res.data.events;
      }
      if (cancelled || Object.keys(patch).length === 0) return;
      setConvos((prev) => prev.map((c) => c.id !== activeId ? c : {
        ...c,
        turns: c.turns.map((t) => {
          const evs = patch[t.run.id ?? ""];
          return evs ? { ...t, run: { ...t.run, events: evs } } : t;
        }),
      }));
    })();
    return () => { cancelled = true; };
  }, [agentId, activeId, turns]);

  // 服务端会话历史：本机 localStorage 只是缓存。换浏览器/清缓存/换域名后靠这里找回，
  // 且服务端按 (tenant, agent, member) 过滤 —— 只能看到自己的 run。
  const serverConvs = useQuery({
    queryKey: ["convHistory", agentId ?? ""],
    enabled: Boolean(agentId && convStoreKey) && (convOpen || convos.length === 0),
    queryFn: async () => {
      const res = await api.GET("/conversations", { params: { query: { agent_id: agentId as string } } });
      return res.error ? [] : (res.data ?? []);
    },
  });

  const sidOfKey = (key?: string) => (key ?? "").split("|").pop() ?? "";

  // 打开服务端会话：本机已有同 sid 的直接切；没有就按 run 列表回放出一个本地会话。
  const openServerConv = async (brief: components["schemas"]["Conversation"]) => {
    const key = brief.conversation_key ?? "";
    const sid = sidOfKey(key);
    if (!sid) return;
    const exists = convos.find((c) => c.sid === sid);
    if (exists) {
      setActiveId(exists.id);
      setConvOpen(false);
      return;
    }
    const res = await api.GET("/conversations/runs", {
      params: { query: { agent_id: agentId as string, key } },
    });
    if (res.error) {
      setError(errText(res.error));
      return;
    }
    const conv: Conv = {
      id: `c_${sid}`,
      sid,
      title: (brief.title ?? "").trim() || "历史会话",
      updatedAt: new Date(brief.last_at_ms ?? Date.now()).toISOString(),
      // 服务端 status 是自由字符串（DB 里的历史值可能早于当前枚举），按 Turn 断言一次即可。
      turns: (res.data ?? []).map((r) => ({
        id: `srv_${r.run_id}`,
        userText: r.question ?? "",
        latencyMs: 0,
        run: { id: r.run_id ?? "", status: r.status ?? "succeeded", outputs: { answer: r.answer ?? "" } },
      })) as Turn[],
    };
    setConvos((prev) => [conv, ...prev.filter((c) => c.sid !== sid)].slice(0, 20));
    setActiveId(conv.id);
    setConvOpen(false);
    setError("");
  };

  const newConversation = () => {
    const c = newConv();
    setConvos((prev) => [c, ...prev].slice(0, 20));
    setActiveId(c.id);
    setText("");
    setError("");
    setConvOpen(false);
  };

  const renameConv = () => {
    const t = renameText.trim();
    if (!renameFor || !t) return;
    setConvos((prev) => prev.map((c) => (c.id === renameFor.id ? { ...c, title: t } : c)));
    setRenameFor(null);
  };

  const removeConv = () => {
    if (!delFor) return;
    const rest = convos.filter((c) => c.id !== delFor.id);
    if (rest.length === 0) {
      const c = newConv();
      setConvos([c]);
      setActiveId(c.id);
    } else {
      setConvos(rest);
      if (active.id === delFor.id) setActiveId(rest[0].id);
    }
    setDelFor(null);
  };

  const send = async (override?: string) => {
    const q = (override ?? text).trim();
    if (busy || !q) return;
    setBusy(true);
    setError("");
    let targetId = agentId ?? "";
    if (!targetId && ensureAgentId) {
      const created = await ensureAgentId();
      if (!created) {
        setBusy(false);
        return;
      }
      targetId = created;
    }
    if (!targetId) {
      setBusy(false);
      setError("请先填写 Agent 名称并保存草稿后再试跑");
      return;
    }
    const t0 = performance.now();
    const { data, error: err } = await api.POST("/agents/{id}/simulate", {
      params: { path: { id: targetId } },
      body: {
        text: q,
        conversation_key: `studio|${targetId}|${active.sid}`,
        model_route: active.modelRoute || undefined,
        // E1：附件引用（正文在对象存储）。
        attachments: attach.length > 0 ? (attach) : undefined,
        // async：立刻拿到 run（status=running），UI 才能显示「运行中」并允许插话纠偏；
        // 同步阻塞到终态的接口会让 /steer 永远不可达。
        async: true,
      },
    });
    const latencyMs = Math.round(performance.now() - t0);
    setBusy(false);
    if (err || !data) {
      setError(errText(err));
      return;
    }
    const turnID = data.id ?? `${Date.now()}`;
    const turn: Turn = { id: turnID, userText: q, run: data, latencyMs };
    setConvos((prev) => prev.map((c) => (c.id !== active.id ? c : {
      ...c,
      title: c.turns.length === 0 && c.title === "新会话" ? titleFrom(q) : c.title,
      updatedAt: new Date().toISOString(),
      turns: [...c.turns, turn],
    })));
    if (!override) setText("");
    setAttach([]); // 附件只对本次消息有效（下一轮不该重复上传）
    // 轮询到暂停/终态：卡片状态、审批/表单、产物都要靠它出现。
    const runId = data.id;
    if (!runId) return;
    for (let i = 0; i < 120; i++) {
      await new Promise((r) => setTimeout(r, 700));
      const fresh = await api.GET("/runs/{id}", { params: { path: { id: runId } } });
      if (!fresh.data) continue;
      setConvos((prev) => prev.map((c) => (c.id !== active.id ? c : {
        ...c,
        turns: c.turns.map((x) => (x.id === turnID ? { ...x, run: fresh.data! } : x)),
      })));
      if (["paused", "succeeded", "failed", "cancelled"].includes(fresh.data.status ?? "")) break;
    }
  };

  /** 提交 HITL 表单：失败时保留卡片（pending 不消耗，用户可补填后重提）。 */
  const submitForm = async (turnIdx: number, taskID: string, json: string) => {
    const runId = turns[turnIdx]?.run.id;
    if (!runId) return;
    setBusy(true);
    setError("");
    const res = await api.POST("/runs/{id}/resume", {
      params: { path: { id: runId } },
      body: { task_id: taskID, decision: json },
    });
    if (res.error) {
      setBusy(false);
      setError(errText(res.error));
      return;
    }
    // 非 RESUMED 必须说出来：DUPLICATE 就是「这个 task 已经答过了」，
    // 静默下去用户只会反复点同一个按钮。
    if (res.data?.result && res.data.result !== "RESUMED") {
      setBusy(false);
      setError(res.data.toast || (res.data.result === "DUPLICATE" ? "这条待办已作答，正在刷新" : `未能提交（${res.data.result}）`));
      await pendingQ.refetch();
      return;
    }
    // 提交成功就立刻给反馈：乐观把这一轮标成 running（卡片消失、按钮不再转圈），
    // 真正的状态由后台轮询补上。之前的写法把界面锁在 busy 里等 30s，
    // 看起来就是「一直转圈」——而模型可能早就问了下一个问题。
    setConvos((prev) => prev.map((c) => (c.id !== active.id ? c : {
      ...c,
      turns: c.turns.map((x, i) => (i === turnIdx ? { ...x, run: { ...x.run, status: "running" } } : x)),
    })));
    setBusy(false);
    void pendingQ.refetch();
    void (async () => {
      for (let i = 0; i < 60; i++) {
        await new Promise((r) => setTimeout(r, 1500));
        const fresh = await api.GET("/runs/{id}", { params: { path: { id: runId } } });
        if (fresh.error || !fresh.data) return;
        if (["queued", "running", "cancelling"].includes(fresh.data.status ?? "")) continue;
        setConvos((prev) => prev.map((c) => (c.id !== active.id ? c : {
          ...c,
          updatedAt: new Date().toISOString(),
          turns: c.turns.map((x, k) => (k === turnIdx ? { ...x, run: fresh.data! } : x)),
        })));
        void pendingQ.refetch();
        return;
      }
    })();
  };

  const steer = async () => {
    const q = text.trim();
    const turn = turns[turns.length - 1];
    const runId = turn?.run.id;
    if (!q || !runId) return;
    setSteering(true);
    setError("");
    const res = await api.POST("/runs/{id}/steer", { params: { path: { id: runId } }, body: { text: q } });
    setSteering(false);
    if (res.error) {
      setError(errText(res.error));
      return;
    }
    const depth = res.data?.queue_depth ?? 1;
    setSteers((prev) => ({ ...prev, [runId]: [...(prev[runId] ?? []), { id: String(Date.now()), text: q, depth, adopted: false }] }));
    setText("");
    // 轮询终态：间或刷新 run 以便看到 run.agent.steered（模型采纳）与最终回答。
    for (let i = 0; i < 30; i++) {
      await new Promise((r) => setTimeout(r, 1000));
      const fresh = await api.GET("/runs/{id}", { params: { path: { id: runId } } });
      if (fresh.data) {
        setConvos((prev) => prev.map((c) => (c.id !== active.id ? c : {
          ...c,
          turns: c.turns.map((x, i) => (i === turns.length - 1 ? { ...x, run: fresh.data! } : x)),
        })));
        if (!["queued", "running", "cancelling"].includes(fresh.data.status ?? "")) break;
      }
    }
  };

  const decide = async (turnIdx: number, decision: "approve" | "deny") => {
    const turn = turns[turnIdx];
    const runId = turn?.run.id;
    if (!runId) return;
    const taskID = pendingTask(turn.run);
    if (!taskID) return;
    setBusy(true);
    setError("");
    const res = await api.POST("/runs/{id}/resume", {
      params: { path: { id: runId } },
      body: { task_id: taskID, decision },
    });
    if (res.error) {
      setBusy(false);
      setError(errText(res.error));
      return;
    }
    let fresh = await api.GET("/runs/{id}", { params: { path: { id: runId } } });
    // 批准后 run 是异步继续执行的，必须轮询到终态，否则 UI 永远停在“执行中”。
    for (let i = 0; i < 30 && fresh.data && ["queued", "running", "cancelling"].includes(fresh.data.status ?? ""); i++) {
      await new Promise((r) => setTimeout(r, 1000));
      fresh = await api.GET("/runs/{id}", { params: { path: { id: runId } } });
    }
    setBusy(false);
    if (fresh.error || !fresh.data) {
      setError(errText(fresh.error));
      return;
    }
    setConvos((prev) => prev.map((c) => (c.id !== active.id ? c : {
      ...c,
      updatedAt: new Date().toISOString(),
      turns: c.turns.map((x, i) => (i === turnIdx ? { ...x, run: fresh.data! } : x)),
    })));
  };

  return (
    <div className="pg">
      <div className="pg-head">
        <div className="bar" style={{ gap: 8 }}>
          <Avatar name={agentName || "Agent"} avatarURL={avatar} size={22} />
          <b>{title}</b>
          {draftBadge && <span className="st wait"><i />草稿预览</span>}
        </div>
        <div className="pg-tools">
          {modeSwitch && agentId && <ModeQuick agentId={agentId} />}
          {convStoreKey && (
            <span className="dropdown">
              <button type="button" className="field" title="切换会话" onClick={() => setConvOpen((v) => !v)}>
                <span className="k">会话</span>
                <span className="v" style={{ maxWidth: 120 }}>{active.title}</span>
                <span className="chev"><ChevronDown size={11} /></span>
              </button>
              {convOpen && (
                <>
                  <div style={{ position: "fixed", inset: 0, zIndex: 30 }} onClick={() => setConvOpen(false)} />
                  <div className="pop down conv-pop" style={{ zIndex: 40 }}>
                    {convos.map((c) => (
                      <div key={c.id} className={"conv-row" + (c.id === active.id ? " on" : "")}>
                        <button type="button" className="conv-pick"
                          onClick={() => { setActiveId(c.id); setConvOpen(false); setError(""); }}>
                          <span className="nm">{c.title || "新会话"}</span>
                          <span className="hint">{fmtTime(c.updatedAt)}</span>
                        </button>
                        <button type="button" className="more" title="重命名" aria-label="重命名会话"
                          onClick={() => { setRenameFor(c); setRenameText(c.title); setConvOpen(false); }}>
                          <Pencil size={12} />
                        </button>
                        <button type="button" className="more" title="删除" aria-label="删除会话"
                          onClick={() => { setDelFor(c); setConvOpen(false); }}>
                          <Trash size={12} />
                        </button>
                      </div>
                    ))}
                    {(serverConvs.data ?? []).filter((v) => !convos.some((c) => c.sid === sidOfKey(v.conversation_key))).length > 0 && (
                      <>
                        <div className="conv-sec">服务端历史（换设备/清缓存也能找回）</div>
                        {(serverConvs.data ?? [])
                          .filter((v) => !convos.some((c) => c.sid === sidOfKey(v.conversation_key)))
                          .map((v) => (
                            <div key={v.conversation_key} className="conv-row">
                              <button type="button" className="conv-pick" onClick={() => void openServerConv(v)}>
                                <span className="nm">{v.title || "历史会话"}</span>
                                <span className="hint">{v.runs ?? 0} 轮 · {fmtTime(new Date(v.last_at_ms ?? Date.now()).toISOString())}</span>
                              </button>
                            </div>
                          ))}
                      </>
                    )}
                  </div>
                </>
              )}
            </span>
          )}
          <button type="button" className="btn sm outline" onClick={newConversation}
            disabled={busy || (!convStoreKey && turns.length === 0)}
            title={convStoreKey ? "新建会话" : "清空上下文并开启新会话"}>
            {convStoreKey ? <Plus size={12} /> : <Trash size={12} />}{convStoreKey ? "新会话" : "新对话"}
          </button>
        </div>
      </div>

      <div className="pg-body" ref={bodyRef}>
        {turns.length === 0 && (
          <div className="pg-welcome">
            <Avatar name={agentName || "Agent"} avatarURL={avatar} size={36} />
            <div className="pg-welcome-title">{agentName || "未命名 Agent"}</div>
            <div className="pg-welcome-text">
              {openingStatement?.trim() || "发送一句话测试提示词、模型路由、多轮记忆压缩与审批流。"}
            </div>
            {suggestedQuestions.length > 0 && (
              <div className="pg-suggests">
                {suggestedQuestions.map((q, i) => (
                  <button key={i} type="button" className="pg-suggest" disabled={busy} onClick={() => void send(q)}>
                    {q}
                  </button>
                ))}
              </div>
            )}
          </div>
        )}

        {turns.map((t, idx) => {
          const ans = answerOf(t.run);
          const trace = buildTrace(t.run.events);
          const rounds = answeredRounds(t.run.events);
          const mem = memoryMeta(t.run);
          return (
            <div key={t.id} className="pg-turn">
              <div className="pg-bubble user">{t.userText}</div>
              <div className="pg-bubble bot">
                <div className="pill-row" style={{ marginBottom: 6 }}>
                  {(() => {
                    const kind = (pendingOf(t.run.id) ?? latestUnansweredTask(t.run.events))
                      ?.interaction_kind as PendingKind;
                    const v = describeStatus({ status: t.run.status, pending: kind,
                      startedAtMs: trace.startedAtMs, now, durationMs: trace.durationMs });
                    return <span className={"st " + v.tone}><i />{v.label}</span>;
                  })()}
                  <span className="field"><span className="k">耗时</span><span className="v">{t.latencyMs}ms</span></span>
                  <button type="button" className="btn sm outline"
                    onClick={() => setTraceFor((v) => (v === t.run.id ? null : (t.run.id ?? null)))}>
                    {traceFor === t.run.id ? "回到对话" : "轨迹 Trace"}
                  </button>
                  {mem && mem.historyTurns > 0 && (
                    <span className="field"><span className="k">记忆</span><span className="v">{mem.historyTurns} 轮</span></span>
                  )}
                  {mem?.compacted && (
                    <span className="st ok"><i />已自动压缩{mem.compactedTurns > 0 ? ` ${mem.compactedTurns} 轮` : ""}</span>
                  )}
                </div>


                {(steers[t.run.id ?? ""] ?? []).map((s) => {
                  // 模型采纳 = 事件流里出现了 run.agent.steered（只记条数与字符数）。
                  const adopted = (t.run.events ?? []).some((e) => e.type === "run.agent.steered");
                  return (
                    <div className="steer-pill" key={s.id}>
                      <span className="tag">已插话纠偏</span>
                      <span className="steer-text">{s.text}</span>
                      <span className={adopted ? "st ok" : "hint"}>
                        <i />{adopted ? "模型已采纳" : "已排队，等待下一轮"}
                      </span>
                    </div>
                  );
                })}

                {t.run.status === "failed" && (
                  // 上游错误体常是几百字的 JSON：默认折叠成一行摘要，展开后限高可滚。
                  // 用原生 <details>，不引折叠组件。
                  <details className="err-fold" style={{ marginBottom: 6 }}>
                    <summary>{t.run.error_code ?? "SB-RUN-1000"} {firstLine(t.run.error_detail ?? "执行失败")}</summary>
                    <pre className="err-detail">{t.run.error_detail ?? "执行失败"}</pre>
                  </details>
                )}

                {ans && <Md text={ans} className="pg-ans" />}

                {traceFor === t.run.id ? (
                  <RunTracePanel runId={t.run.id ?? ""} />
                ) : null}

                {rounds.length > 0 && (
                  // 已回答的问题必须留在输出里：否则用户翻历史只看得到最后一轮，前面答过的全消失。
                  <details className="qa-rounds" style={{ marginTop: 6 }}>
                    <summary className="hint">已回答 {rounds.length} 轮</summary>
                    <div className="toolrows">
                      {rounds.map((r) => (
                        <div className="qa-round" key={r.taskID}>
                          {r.questions.map((q, qi) => (
                            <div className="qa-q" key={qi}>Q：{q}</div>
                          ))}
                          <div className="qa-a">A：{r.answer}</div>
                        </div>
                      ))}
                    </div>
                  </details>
                )}

                {trace.items.length > 0 && (
                  // 一条时间线：思考块与工具调用按 seq 交替 —— 这就是模型真实走过的顺序。
                  // 折叠时一行摘要（工作了 N 分 M 秒），展开后逐条；思考块本身可再展开看全文。
                  <details className="trace-block" style={{ marginTop: 6 }}>
                    <summary className="hint">
                      {["queued", "running", "cancelling"].includes(t.run.status ?? "") && trace.startedAtMs > 0
                        ? `正在工作 · ${humanElapsed(now - trace.startedAtMs)} · ${trace.tools} 次工具调用`
                        : trace.label}
                    </summary>
                    <div className="toolrows">
                      {trace.items.map((it) => it.kind === "think" ? (
                        <details className="trace-think" key={`t${it.seq}`}>
                          <summary>已思考</summary>
                          <div className="think-body">{it.text}</div>
                        </details>
                      ) : (
                        <div className={"toolrow" + (it.bad ? " bad" : "")} key={`${it.kind}${it.seq}`}
                          title={it.kind === "tool" ? it.name : ""}>
                          <span className="ic">{it.kind === "tool" ? "▸" : "•"}</span>
                          <span className="nm">{it.label}</span>
                          <span className="dt">{it.detail}</span>
                        </div>
                      ))}
                    </div>
                  </details>
                )}

                {/* 追问/审批卡片按输出顺序排在答案与轨迹之后：模型先说话，再提问。 */}
                {t.run.status === "paused" && (() => {
                  const live = pendingOf(t.run.id) ?? latestUnansweredTask(t.run.events);
                  const taskID = live?.task_id ?? pendingTask(t.run);
                  // 表单：优先用服务端 payload（FormSchema 原文），没有再退回事件。
                  const schema = parseFormSchema(live?.payload) ?? pendingForm(t.run)?.schema ?? null;
                  if (schema) {
                    return (
                      <HitlFormCard schema={schema} submitting={busy}
                        onSubmit={(json) => void submitForm(idx, taskID, json)} />
                    );
                  }
                  const questions = questionsOf(live?.payload as Record<string, unknown> | undefined);
                  const ask = questions.length > 0
                    ? { taskID, questions }
                    : pendingAsk(t.run);
                  if (ask) {
                    return (
                      <AskUserCard questions={ask.questions} submitting={busy}
                        onSubmit={(answer) => void submitForm(idx, ask.taskID, answer)} />
                    );
                  }
                  return (
                    <div className="subcard" style={{ marginBottom: 8 }}>
                      <div className="hint">触发人工审批节点，确认后继续执行：</div>
                      <div className="pill-row">
                        <button type="button" className="btn primary sm" disabled={busy} onClick={() => void decide(idx, "approve")}>批准继续</button>
                        <button type="button" className="btn outline sm" disabled={busy} onClick={() => void decide(idx, "deny")}>拒绝</button>
                      </div>
                    </div>
                  );
                })()}
              </div>
            </div>
          );
        })}
      </div>

      <ErrBar text={error} onClose={() => setError("")} />

      {attach.length > 0 && (
        <div className="pill-row" style={{ padding: "0 10px 6px" }}>
          {attach.map((a) => (
            <span key={a.object_key} className="tag">
              {a.filename}
              <button type="button" className="more" style={{ width: 16, height: 16 }}
                onClick={() => setAttach((l) => l.filter((x) => x.object_key !== a.object_key))}>×</button>
            </span>
          ))}
        </div>
      )}

      {lastRun && (
        // 会话状态条：一眼看出「在干活」还是「在等我」。运行中时长每秒递增。
        <div className="pg-statusbar">
          {(() => {
            const kind = (pendingOf(lastRun.id) ?? latestUnansweredTask(lastRun.events))
              ?.interaction_kind as PendingKind;
            const v = describeStatus({ status: lastRun.status, pending: kind,
              startedAtMs: buildTrace(lastRun.events).startedAtMs, now,
              durationMs: buildTrace(lastRun.events).durationMs });
            return <span className={"st " + v.tone}><i />{v.label}</span>;
          })()}
          {runningRun && <span className="hint">发送将注入当前任务（插话纠偏）</span>}
        </div>
      )}

      <div className="pg-compose">
        <label className="pg-clip" style={{ cursor: "pointer" }} title="上传附件（≤20MB，最多 5 个）">
          {uploading ? <Spinner /> : <Paperclip size={16} />}
          <input type="file" multiple style={{ display: "none" }} disabled={uploading}
            onChange={(e) => void uploadFiles(e.target.files)} />
        </label>
        <input
          className="pg-field"
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => { if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); void send(); } }}
          placeholder={runningRun ? "任务正在运行：发送将注入当前任务（Enter 发送）" : "输入消息测试多轮对话（Enter 发送）"}
          disabled={busy || steering}
        />
        {/* 模型切换：只影响本会话后续的 run（服务端会按归属人再校验一次可用性） */}
        <span className="dropdown pg-model">
          <button type="button" className="pg-model-btn" title="切换本会话使用的模型"
            onClick={() => setModelOpen((v) => !v)} disabled={busy}>
            <span className="nm">{active.modelRoute ? (pickedRoute?.display_name || active.modelRoute.replace(/^route:/, "")) : "跟随 Agent"}</span>
            <span className="chev"><ChevronDown size={11} /></span>
          </button>
          {modelOpen && (
            <>
              <div style={{ position: "fixed", inset: 0, zIndex: 30 }} onClick={() => setModelOpen(false)} />
              <div className="pop up" style={{ zIndex: 40, minWidth: 240 }}>
                <button type="button" className="conv-pick" onClick={() => {
                  setConvos((prev) => prev.map((c) => (c.id === active.id ? { ...c, modelRoute: undefined } : c)));
                  setModelOpen(false);
                }}>
                  <span className="nm">跟随 Agent 设定</span>
                  <span className="hint">默认</span>
                </button>
                {(routesQ.data ?? []).map((r) => (
                  <button key={r.route_ref} type="button" className="conv-pick"
                    onClick={() => {
                      setConvos((prev) => prev.map((c) => (c.id === active.id ? { ...c, modelRoute: r.route_ref } : c)));
                      setModelOpen(false);
                    }}>
                    <span className="nm">{r.display_name || r.name}</span>
                    <span className="hint">{r.model_name}{r.usable === false ? " · 不可用" : ""}</span>
                  </button>
                ))}
              </div>
            </>
          )}
        </span>
        <button type="button" className="pg-send" disabled={runningRun ? (steering || !text.trim()) : (busy || !text.trim())}
          title={runningRun ? "插话纠偏" : "发送"}
          onClick={() => (runningRun ? void steer() : void send())}>
          {steering || busy ? <Spinner /> : <Send size={16} />}
        </button>
      </div>

      {renameFor && (
        <Modal title="重命名会话" width={420} onClose={() => setRenameFor(null)}
          footer={
            <>
              <button type="button" className="btn outline" onClick={() => setRenameFor(null)}>取消</button>
              <button type="button" className="btn primary" disabled={!renameText.trim()} onClick={renameConv}>保存</button>
            </>
          }>
          <input className="inp" value={renameText} maxLength={40} autoFocus
            onChange={(e) => setRenameText(e.target.value)}
            onKeyDown={(e) => { if (e.key === "Enter") renameConv(); }} />
        </Modal>
      )}

      {delFor && (
        <ConfirmModal title="删除会话" danger confirmText="删除"
          body={<>删除会话「{delFor.title || "新会话"}」的本机记录；服务端运行记录与其它会话不受影响。</>}
          onCancel={() => setDelFor(null)} onConfirm={removeConv} />
      )}
    </div>
  );
}

/** 对话头里的权限模式快捷切换：只影响我自己的运行，和 IM 里的 /mode 等价。 */
function ModeQuick({ agentId }: { agentId: string }) {
  const { data, refetch } = useQuery({
    queryKey: ["agent", agentId, "my-mode"],
    queryFn: async () => unwrap(await api.GET("/agents/{id}/my-mode", { params: { path: { id: agentId } } })),
  });
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const cur = modeOf(data?.mode);
  const label = PERMISSION_MODES.find((m) => m.key === cur)?.short ?? cur;

  const set = async (m: PermissionMode | "reset") => {
    setBusy(true);
    const res = await api.PUT("/agents/{id}/my-mode", { params: { path: { id: agentId } }, body: { mode: m } });
    setBusy(false);
    setOpen(false);
    if (res.error) {
      showAlert(errText(res.error), "无法切换权限模式");
      return;
    }
    await refetch();
  };

  return (
    <span className="dropdown">
      <button type="button" className="field" disabled={busy} title="我的权限模式：只影响我自己的运行（IM 里用 /mode）"
        onClick={() => setOpen((v) => !v)}>
        <span className="k">模式</span>
        <span className="v">{label}</span>
        <span className="chev"><ChevronDown size={11} /></span>
      </button>
      {open && (
        <>
          <div style={{ position: "fixed", inset: 0, zIndex: 30 }} onClick={() => setOpen(false)} />
          <div className="pop down" style={{ zIndex: 40, minWidth: 210 }}>
            {PERMISSION_MODES.map((m) => {
              return (
                <button key={m.key} type="button"
                  className={cur === m.key ? "on" : ""}
                  title={m.desc}
                  onClick={() => void set(m.key)}>
                  {m.icon}{m.short}{cur === m.key ? " ✓" : ""}
                </button>
              );
            })}
            <div className="sep" />
            <button type="button" onClick={() => void set("reset")}>恢复创建者默认（{data?.creator_default ?? "—"}）</button>
          </div>
        </>
      )}
    </span>
  );
}