import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap } from "../api/queries";
import type { components } from "../api/schema";
import { ErrBar, Spinner } from "../ui/kit";

type RunTrace = components["schemas"]["RunTrace"];
type TraceStep = components["schemas"]["TraceStep"];

/**
 * Trace 透视台：把一次 run 的事件流按时间轴摊开。
 *
 * 为什么不做成图（甘特/瀑布图）：一次 run 通常 5–30 步，表格比图形更快扫到异常
 * （红标 degraded/truncated、decision≠allow），而图形要自己做缩放与 tooltip。
 */
export function RunTracePanel({ runId }: { runId: string }) {
  const { data, error, isLoading } = useQuery({
    queryKey: qk.runTrace(runId),
    queryFn: async () => unwrap(await api.GET("/runs/{id}/trace", { params: { path: { id: runId } } })),
  });

  if (isLoading && !data) {
    return (
      <div className="trace-panel">
        <Spinner />
      </div>
    );
  }
  return (
    <div className="trace-panel">
      <ErrBar text={error ? errText(error) : ""} onClose={() => undefined} />
      {data ? <TraceBody trace={data} /> : null}
    </div>
  );
}

function TraceBody({ trace }: { trace: RunTrace }) {
  const steps = trace.steps ?? [];
  return (
    <>
      <div className="trace-head">
        <span className="field">
          <span className="k">trace</span>
          <span className="v mono" title={trace.trace_id ?? ""}>
            {(trace.trace_id ?? "").slice(0, 16) || "—"}
          </span>
        </span>
        <span className="field">
          <span className="k">耗时</span>
          <span className="v">{fmtMs(trace.total_duration_ms ?? 0)}</span>
        </span>
        <span className="field">
          <span className="k">token</span>
          <span className="v">{trace.total_tokens ?? 0}</span>
        </span>
        {trace.linked_span_ctx ? (
          // 有 link = 这条 run 暂停过：两段执行在同一条 trace 下，靠 link 关联。
          <span className="st ok" title={trace.linked_span_ctx}>
            <i />
            已恢复执行（span 链接）
          </span>
        ) : null}
        {trace.truncated ? <span className="st warn"><i />步骤已截断</span> : null}
        
      </div>
      {steps.length === 0 ? (
        <div className="hint">这次运行没有可展示的步骤。</div>
      ) : (
        <div className="trace-table">
          <div className="trace-row head">
            <span>#</span>
            <span>阶段</span>
            <span>耗时</span>
            <span>详情</span>
          </div>
          {steps.map((s) => (
            <TraceRow key={`${s.seq}-${s.type}`} step={s} />
          ))}
        </div>
      )}
    </>
  );
}

function TraceRow({ step }: { step: TraceStep }) {
  const bad = Boolean(step.degraded) || Boolean(step.truncated) || (step.decision && step.decision !== "allow" && step.decision !== "approved");
  return (
    <div className={bad ? "trace-row bad" : "trace-row"}>
      <span className="mono">{step.seq}</span>
      <span>
        {step.label}
        {step.tool ? <span className="mono hint"> · {step.tool}</span> : null}
      </span>
      <span className="mono">{fmtMs(step.duration_ms ?? 0)}</span>
      <span className="trace-detail">
        {step.args_hash ? <span className="tag mono">{step.args_hash}</span> : null}
        {step.decision ? <span className="tag">{step.decision}</span> : null}
        {step.degraded ? <span className="tag warn">degraded</span> : null}
        {step.truncated ? <span className="tag warn">truncated</span> : null}
        {step.detail ? <span className="hint">{step.detail}</span> : null}
      </span>
    </div>
  );
}

function fmtMs(ms: number): string {
  if (ms <= 0) return "—";
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}
