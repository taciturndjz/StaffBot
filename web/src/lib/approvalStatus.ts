import type { components } from "../api/schema";

export type Approval = components["schemas"]["ApprovalRequest"];

/** 「我的申请」的状态分类（默认落在待审批）。 */
export type MineStatus = "pending" | "approved" | "rejected" | "cancelled" | "all";

export const MINE_TABS: { value: MineStatus; label: string }[] = [
  { value: "pending", label: "待审批" },
  { value: "approved", label: "已通过" },
  { value: "rejected", label: "已驳回" },
  { value: "cancelled", label: "已取消" },
  { value: "all", label: "全部" },
];

const KNOWN: Exclude<MineStatus, "all">[] = ["pending", "approved", "rejected", "cancelled"];

/**
 * 按状态计数：未知状态（未来新增/脏数据）只进「全部」，不静默塞进某个分类。
 * 纯函数，分栏角标与列表共用同一份判定，避免「角标 2、点进去 1」。
 */
export function countByStatus(list: Approval[]): Record<MineStatus, number> {
  const out: Record<MineStatus, number> = { pending: 0, approved: 0, rejected: 0, cancelled: 0, all: list.length };
  for (const a of list) {
    const s = a.status ?? "";
    if ((KNOWN as string[]).includes(s)) out[s as Exclude<MineStatus, "all">] += 1;
  }
  return out;
}

export function filterByStatus(list: Approval[], status: MineStatus): Approval[] {
  return status === "all" ? list : list.filter((a) => a.status === status);
}
