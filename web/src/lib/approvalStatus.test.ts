import { describe, expect, it } from "vitest";
import { countByStatus, filterByStatus, MINE_TABS, type Approval } from "./approvalStatus";

const row = (id: string, status?: string): Approval => ({ id, status: status as Approval["status"] });

describe("countByStatus", () => {
  it("逐状态计数，全部=总条数", () => {
    const c = countByStatus([row("1", "pending"), row("2", "approved"), row("3", "approved"), row("4", "rejected"), row("5", "cancelled")]);
    expect(c).toEqual({ pending: 1, approved: 2, rejected: 1, cancelled: 1, all: 5 });
  });

  it("未知/空状态只计入「全部」——不能悄悄混进某个分类", () => {
    const c = countByStatus([row("1", "expired"), row("2", undefined)]);
    expect(c).toEqual({ pending: 0, approved: 0, rejected: 0, cancelled: 0, all: 2 });
  });

  it("空列表全 0", () => {
    expect(countByStatus([])).toEqual({ pending: 0, approved: 0, rejected: 0, cancelled: 0, all: 0 });
  });
});

describe("filterByStatus", () => {
  const list = [row("1", "pending"), row("2", "approved"), row("3", "pending")];

  it("按状态过滤，all 返回原样", () => {
    expect(filterByStatus(list, "pending").map((a) => a.id)).toEqual(["1", "3"]);
    expect(filterByStatus(list, "rejected")).toEqual([]);
    expect(filterByStatus(list, "all")).toHaveLength(3);
  });

  it("角标与列表用同一判定：某状态计数 = 该状态过滤后的长度", () => {
    const c = countByStatus(list);
    for (const t of MINE_TABS) {
      expect(filterByStatus(list, t.value)).toHaveLength(c[t.value]);
    }
  });
});
