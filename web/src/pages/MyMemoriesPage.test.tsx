import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

const GET = vi.fn();
const DELETE = vi.fn();

vi.mock("../api/client", () => ({
  api: {
    GET: (...a: unknown[]) => GET(...a),
    PUT: vi.fn(),
    POST: vi.fn(),
    DELETE: (...a: unknown[]) => DELETE(...a),
  },
  errText: (e: unknown) => (e && typeof e === "object" && "message" in e ? String((e as { message: unknown }).message) : String(e ?? "")),
}));

vi.mock("../api/queries", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/queries")>();
  return { ...actual, useInvalidate: () => () => {} };
});

vi.mock("../session", () => ({
  useSession: () => ({ session: { member: { id: "m1", display_name: "测试成员", avatar_url: "", team_name: "研发一组", manager_name: "测试组长" } }, isEnterpriseAdmin: false }),
  roleLabel: (r: string) => r,
}));

import { ToastHost } from "../ui/kit";
import { MyMemoriesPage } from "./MyMemoriesPage";

const mems = [
  { id: "mem-1", category: "偏好", content: "习惯用中文表格回答", updated_at: "2026-12-01T00:00:00Z" },
];

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MyMemoriesPage />
      <ToastHost />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  GET.mockReset();
  DELETE.mockReset();
  GET.mockResolvedValue({ data: { memories: mems }, error: undefined, response: { ok: true, headers: new Headers() } });
});

afterEach(cleanup);

describe("MyMemoriesPage", () => {
  it("列出记忆正文与条数", async () => {
    renderPage();
    expect(await screen.findByText("习惯用中文表格回答")).toBeTruthy();
    expect(screen.getByText("1 条")).toBeTruthy();
  });

  it("删除失败必须显示为错误，不能因为共用 msg 状态而显示成成功", async () => {
    // 这是上一轮 review 抓到的真缺陷：ok 曾恒为 true，删除失败也报「已删除」。
    DELETE.mockResolvedValue({ data: undefined, error: { message: "记忆不存在" }, response: { ok: false, headers: new Headers() } });
    renderPage();
    await screen.findByText("习惯用中文表格回答");
    fireEvent.click(screen.getByRole("button", { name: "删除" }));
    expect(await screen.findByText("记忆不存在")).toBeTruthy();
    expect(screen.queryByText("已删除该条记忆")).toBeNull();
  });

  it("删除成功显示成功提示并带上正确的路径 id", async () => {
    DELETE.mockResolvedValue({ data: { deleted: true }, error: undefined, response: { ok: true, headers: new Headers() } });
    renderPage();
    await screen.findByText("习惯用中文表格回答");
    fireEvent.click(screen.getByRole("button", { name: "删除" }));
    await waitFor(() => expect(DELETE).toHaveBeenCalled());
    expect(DELETE.mock.calls[0][0]).toBe("/me/memories/{id}");
    expect(DELETE.mock.calls[0][1].params.path.id).toBe("mem-1");
    expect(await screen.findByText("已删除该条记忆")).toBeTruthy();
  });
});
