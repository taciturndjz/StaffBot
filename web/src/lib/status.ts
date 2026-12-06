/** 会话/运行的「状态灯」：一个入口决定文案、颜色与是否在走计时。 */

export type RunState = "running" | "paused" | "done" | "failed" | "cancelled" | "queued";

export type StatusView = {
  state: RunState;
  /** 人读文案（运行中带实时时长）。 */
  label: string;
  tone: "active" | "wait" | "ok" | "bad" | "idle";
  /** 是否需要在界面上每秒刷新（运行中才刷新）。 */
  ticking: boolean;
};

export type PendingKind = "ask_user" | "form_input" | "approval" | undefined;

/** 毫秒 → 「3 分 12 秒」/「12 秒」/「1 小时 2 分」。 */
export function humanElapsed(ms: number): string {
  const sec = Math.max(0, Math.floor(ms / 1000));
  if (sec < 60) return `${sec} 秒`;
  const m = Math.floor(sec / 60);
  if (m < 60) return sec % 60 === 0 ? `${m} 分` : `${m} 分 ${sec % 60} 秒`;
  const h = Math.floor(m / 60);
  return `${h} 小时 ${m % 60} 分`;
}

/**
 * 把 run 状态 + 待办类型翻成一句话。
 *
 * 为什么要单独一个函数：之前界面靠 `Status` 组件把 `paused` 一律显示成
 * 「等待人工确认」，运行中又没有任何计时，用户根本分不清「在干活」还是「在等我」。
 */
export function describeStatus(opts: {
  status?: string;
  pending?: PendingKind;
  startedAtMs?: number;
  now?: number;
  durationMs?: number;
}): StatusView {
  const { status, pending, startedAtMs, durationMs } = opts;
  const now = opts.now ?? Date.now();
  switch (status) {
    case "queued":
      return { state: "queued", label: "排队中", tone: "idle", ticking: false };
    case "running":
    case "cancelling": {
      const ms = startedAtMs && startedAtMs > 0 ? now - startedAtMs : 0;
      return {
        state: "running",
        label: ms > 0 ? `正在工作 · ${humanElapsed(ms)}` : "正在工作",
        tone: "active",
        ticking: true,
      };
    }
    case "paused": {
      const label =
        pending === "ask_user" ? "等待你的回答" : pending === "form_input" ? "等待你填表" : "等待人工确认";
      return { state: "paused", label, tone: "wait", ticking: false };
    }
    case "failed":
      return { state: "failed", label: "执行失败", tone: "bad", ticking: false };
    case "cancelled":
      return { state: "cancelled", label: "已取消", tone: "bad", ticking: false };
    case "succeeded":
    case "resumable":
    case "done":
      return {
        state: "done",
        label: durationMs && durationMs > 0 ? `完成 · 共 ${humanElapsed(durationMs)}` : "已完成",
        tone: "ok",
        ticking: false,
      };
    default:
      return { state: "done", label: status || "已完成", tone: "ok", ticking: false };
  }
}
