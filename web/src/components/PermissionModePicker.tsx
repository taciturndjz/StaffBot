import { useState, type ReactNode } from "react";
import { Check, Clock, Lock, Shield, Zap } from "../ui/icons";

/**
 * 权限模式选择器（对齐 Claude Code 的 plan / default / acceptEdits / bypass）。
 *
 * 为什么是四档而不是一个「要不要审批」开关：
 *   开关只能表达「审批 / 不审批」，而真实需求是「先只读规划 → 逐步放手 → 关键动作才卡」。
 * 后端权威在 contracts/dsl.PermissionModes；这里只做展示与选择，非法/越权由服务端 422/403 拦。
 */
export type PermissionMode = "plan" | "default" | "accept_edits" | "bypass";

export const PERMISSION_MODES: {
  key: PermissionMode;
  label: string;
  short: string;
  desc: string;
  icon: ReactNode;
  tone: "quiet" | "accent" | "warn";
}[] = [
  {
    key: "plan", label: "只读规划", short: "只读",
    desc: "不执行写操作、不调用变更工具：先给出执行计划，人工确认后才继续。适合刚上线、还在调优的 Agent。",
    icon: <Clock size={13} />, tone: "quiet",
  },
  {
    key: "default", label: "每次确认", short: "每次确认",
    desc: "每次执行敏感操作前都发送人工确认卡片（IM 点击按钮或控制台批准）。适合高风险、需人工把关的场景。",
    icon: <Shield size={13} />, tone: "accent",
  },
  {
    key: "accept_edits", label: "自动执行", short: "自动执行",
    desc: "对话运行中不再逐步确认，仅在发布上线、渠道绑定、共享、删除等管理操作上走审批。日常自动化推荐。",
    icon: <Zap size={13} />, tone: "quiet",
  },
  {
    key: "bypass", label: "全自动", short: "全自动",
    desc: "跳过运行期人工确认，创建者与使用者都可自由切换（发布/绑定/共享等控制面动作仍走审批）。",
    icon: <Lock size={13} />, tone: "warn",
  },
];

export function modeOf(m?: string): PermissionMode {
  return (m === "plan" || m === "accept_edits" || m === "bypass" ? m : "default");
}

/**
 * 四档模式都是「使用者自己的执行偏好」：任何成员都能自由切换（含全自动），
 * 不需要治理权限、也不走审批。真正的卡点靠 AgentSpec.guardrails.approval_rules 与控制面审批。
 */
export function PermissionModePicker({ value, onChange }: {
  value: string;
  onChange: (m: PermissionMode) => void;
}) {
  const [detail, setDetail] = useState<PermissionMode | null>(null);
  const cur = modeOf(value);

  return (
    <div className="perm-modes" role="radiogroup" aria-label="权限模式">
      {PERMISSION_MODES.map((m) => {
        const on = cur === m.key;
        return (
          <button key={m.key} type="button" role="radio" aria-checked={on}
            className={"perm-mode" + (on ? " on" : "") + (m.tone === "warn" ? " warn" : "")}
            title={m.desc}
            onClick={() => onChange(m.key)}
            onMouseEnter={() => setDetail(m.key)}
            onFocus={() => setDetail(m.key)}>
            <span className="pm-ic">{m.icon}</span>
            <span className="pm-label">{m.short}</span>
            {on && <Check size={12} className="pm-check" />}
          </button>
        );
      })}
      <div className="perm-mode-desc">
        {PERMISSION_MODES.find((m) => m.key === (detail ?? cur))?.desc}
      </div>
    </div>
  );
}

/** 只读展示：列表 / 详情页上的模式胶囊。 */
export function PermissionModeBadge({ value }: { value?: string }) {
  const m = PERMISSION_MODES.find((x) => x.key === modeOf(value))!;
  return (
    <span className={"field" + (m.tone === "accent" ? " accent" : "")} title={m.desc}>
      <span className="v">{m.icon} {m.short}</span>
    </span>
  );
}
