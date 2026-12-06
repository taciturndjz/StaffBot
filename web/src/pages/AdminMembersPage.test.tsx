import { afterEach, describe, expect, it, vi, beforeEach } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

// 页面级测试只关心「渲染 + 交互 → 调用哪个接口」：
// api 客户端与 session 全部替身，绝不发真 fetch（openapi-fetch 会 new Request(相对URL)，Node 里直接抛）。
const GET = vi.fn();
const PUT = vi.fn();
const POST = vi.fn();
const DELETE = vi.fn();

vi.mock("../api/client", () => ({
  api: {
    GET: (...a: unknown[]) => GET(...a),
    PUT: (...a: unknown[]) => PUT(...a),
    POST: (...a: unknown[]) => POST(...a),
    DELETE: (...a: unknown[]) => DELETE(...a),
  },
  errText: (e: unknown) => (e && typeof e === "object" && "message" in e ? String((e as { message: unknown }).message) : String(e ?? "")),
}));

vi.mock("../api/queries", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/queries")>();
  return { ...actual, useInvalidate: () => () => {} };
});

const session = {
  isEnterpriseAdmin: true,
  isAdmin: true,
  primaryRole: "enterprise_admin",
  keys: ["member.manage"],
  member: { id: "u-ea", display_name: "测试管理员" },
};
vi.mock("../session", () => ({
  useSession: () => ({ session, isEnterpriseAdmin: true }),
  roleLabel: (r: string) => r,
}));

import { AdminMembersPage } from "./AdminMembersPage";

const members = [
  { id: "u-ea", display_name: "测试管理员", email: "ea@x.dev", primary_role: "enterprise_admin", is_admin: true, status: "active", team_name: "平台管理", manager_name: "", roles: ["enterprise_admin"] },
  { id: "u-m1", display_name: "测试成员", email: "m1@x.dev", primary_role: "member", is_admin: false, status: "active", team_name: "研发一组", manager_name: "测试组长", roles: ["member"] },
];
const teams = [{ id: "t1", name: "研发一组", member_count: 1 }, { id: "t2", name: "运维二组", member_count: 0 }];

function ok<T>(data: T) {
  return { data, error: undefined, response: { ok: true, headers: new Headers() } };
}

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <AdminMembersPage />
    </QueryClientProvider>,
  );
}

// vitest 未开 globals 时 testing-library 不会自动卸载 DOM：不手动 cleanup 会串到下一个用例。
afterEach(cleanup);

beforeEach(() => {
  GET.mockReset();
  PUT.mockReset();
  POST.mockReset();
  DELETE.mockReset();
  GET.mockImplementation((path: string) => {
    if (path === "/admin/members") return Promise.resolve(ok(members));
    if (path === "/admin/teams") return Promise.resolve(ok(teams));
    return Promise.resolve(ok([]));
  });
  PUT.mockResolvedValue(ok({}));
});

describe("AdminMembersPage", () => {
  it("列出成员与角色标签", async () => {
    renderPage();
    expect(await screen.findByText("测试成员")).toBeTruthy();
    expect(screen.getByText("企业管理员")).toBeTruthy();
    expect(screen.getByText(/共 2 人/)).toBeTruthy();
  });

  it("编辑自己：角色锁定为只读，且不显示停用入口", async () => {
    renderPage();
    await screen.findByText("测试管理员");
    const rows = screen.getAllByRole("button", { name: "编辑" });
    fireEvent.click(rows[0]); // 第一行 = 自己
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/不能修改自己的角色/)).toBeTruthy();
    expect(within(dialog).queryByText(/停用账号/)).toBeNull();
  });

  it("无改动点保存：不发任何写请求（避免空 POST 污染审计）", async () => {
    renderPage();
    await screen.findByText("测试成员");
    const rows = screen.getAllByRole("button", { name: "编辑" });
    fireEvent.click(rows[1]); // 他人
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: /保存/ }));
    await waitFor(() => expect(PUT).not.toHaveBeenCalled());
    expect(POST).not.toHaveBeenCalled();
  });

  it("分页：下一页游标由响应头给出，点「加载更多」按游标追加", async () => {
    const many = Array.from({ length: 2 }, (_, i) => ({
      id: `u-${i}`, display_name: `成员${i}`, email: `m${i}@x.dev`, primary_role: "member",
      is_admin: false, status: "active", team_name: "研发一组", roles: ["member"],
    }));
    GET.mockImplementation((path: string, init: { params?: { query?: { after?: string } } }) => {
      if (path === "/admin/members") {
        const after = init?.params?.query?.after ?? "";
        if (after === "") {
          return Promise.resolve({
            data: many,
            error: undefined,
            response: { ok: true, headers: new Headers({ "X-Next-Cursor": "u-1" }) },
          });
        }
        return Promise.resolve({
          data: [{ ...many[1], id: "u-9", display_name: "成员9" }],
          error: undefined,
          response: { ok: true, headers: new Headers() },
        });
      }
      if (path === "/admin/teams") return Promise.resolve(ok(teams));
      return Promise.resolve(ok([]));
    });

    renderPage();
    expect(await screen.findByText("成员1")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /加载更多/ }));
    expect(await screen.findByText("成员9")).toBeTruthy();
    const second = GET.mock.calls.filter((c) => c[0] === "/admin/members")[1];
    expect(second[1].params.query.after).toBe("u-1");
    // 没有下一页时按钮消失
    await waitFor(() => expect(screen.queryByRole("button", { name: /加载更多/ })).toBeNull());
  });

  it("串行保存：团队更新失败时只发到它为止，并把错误原样上浮", async () => {
    // 先改直属管理员，再让团队更新失败：断言两次请求按顺序、且失败后不再继续。
    PUT.mockImplementation((path: string) => {
      if (path === "/admin/members/{id}/team") {
        return Promise.resolve({ data: undefined, error: { message: "团队不存在" }, response: { ok: false, headers: new Headers() } });
      }
      return Promise.resolve(ok({}));
    });

    renderPage();
    await screen.findByText("测试成员");
    fireEvent.click(screen.getAllByRole("button", { name: "编辑" })[1]);
    const dialog = await screen.findByRole("dialog");

    // Combobox 交互：聚焦输入框展开列表 → 点选项。
    const managerBox = within(dialog).getByPlaceholderText(/留空 = 由企业管理员兜底审批/);
    fireEvent.focus(managerBox);
    fireEvent.click(await within(dialog).findByRole("button", { name: /测试管理员/ }));

    const teamBox = within(dialog).getByPlaceholderText("研发一组");
    fireEvent.focus(teamBox);
    fireEvent.click(await within(dialog).findByRole("button", { name: /运维二组/ }));

    fireEvent.click(within(dialog).getByRole("button", { name: /保存/ }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    // 串行：manager 先、team 后；team 失败即停，不会再发 status/roles。
    expect(PUT.mock.calls.map((c) => c[0])).toEqual(["/admin/members/{id}/manager", "/admin/members/{id}/team"]);
    expect(String(PUT.mock.calls[1][1]?.body?.team_name)).toBe("运维二组");
    expect(await screen.findByText("团队不存在")).toBeTruthy();
  });
});
