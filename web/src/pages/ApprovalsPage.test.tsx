import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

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

vi.mock("../session", () => ({
  useSession: () => ({ session: { member: { id: "u-leader" } }, isEnterpriseAdmin: false }),
  roleLabel: (r: string) => r,
}));

import { ApprovalsPage } from "./ApprovalsPage";

const pending = {
  id: "ap-1",
  kind: "employee_publish",
  applicant_name: "测试成员",
  applicant_avatar: "",
  target_type: "employee",
  target_id: "emp-1",
  status: "pending",
  version: 7, // 乐观锁必须原样带给后端
  assignee_name: "测试组长",
  payload: {},
  created_at: "2026-12-05T00:00:00Z",
};

function ok<T>(data: T) {
  return { data, error: undefined, response: { ok: true, headers: new Headers() } };
}

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <ApprovalsPage mode="review" tab="publish" onTab={() => {}} badgePublish={1} badgeRuntime={0} />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  GET.mockReset();
  PUT.mockReset();
  POST.mockReset();
  DELETE.mockReset();
  GET.mockImplementation((path: string) => {
    if (path === "/approvals") return Promise.resolve(ok([pending]));
    if (path === "/agents") return Promise.resolve(ok([{ id: "emp-1", display_name: "巡检助手" }]));
    return Promise.resolve(ok([]));
  });
  POST.mockResolvedValue(ok({ ...pending, status: "approved" }));
});

afterEach(cleanup);

describe("ApprovalsPage（待我审批）", () => {
  it("驳回必须填意见：不填时拦在前端、一枪不发", async () => {
    renderPage();
    expect(await screen.findByText("测试成员")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "审核" }));
    const dialog = await screen.findByRole("dialog", { name: /巡检助手|测试成员|发布审批/ });

    // 意见为空 → 直接点驳回：应给出提示且不发请求。
    fireEvent.click(within(dialog).getByRole("button", { name: "驳回" }));
    // 错误同时出现在页面顶栏与抽屉内（同一条状态渲染两处）→ 断言至少有一处。
    expect((await screen.findAllByText("驳回申请必须填写审批意见")).length).toBeGreaterThan(0);
    expect(POST).not.toHaveBeenCalled();
  });

  it("批准带乐观锁 version，且端点/版本与行数据一致", async () => {
    renderPage();
    await screen.findByText("测试成员");
    fireEvent.click(screen.getByRole("button", { name: "审核" }));
    const dialog = await screen.findByRole("dialog", { name: /巡检助手|测试成员|发布审批/ });

    fireEvent.click(within(dialog).getByRole("button", { name: /批准/ }));
    await waitFor(() => expect(POST).toHaveBeenCalled());
    const [path, init] = POST.mock.calls[0];
    expect(path).toBe("/admin/approvals/{id}/decide");
    expect(init.params.path.id).toBe("ap-1");
    expect(init.body.version).toBe(7);
    expect(init.body.decision).toBe("approve");
  });

  it("驳回填了意见后按 reject 提交（不夹带 approve）", async () => {
    renderPage();
    await screen.findByText("测试成员");
    fireEvent.click(screen.getByRole("button", { name: "审核" }));
    const dialog = await screen.findByRole("dialog", { name: /巡检助手|测试成员|发布审批/ });

    const input = within(dialog).getByPlaceholderText(/填写审批意见/);
    fireEvent.change(input, { target: { value: "提示词不完整" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "驳回" }));
    const confirm = await screen.findByRole("button", { name: "确认驳回" });
    fireEvent.click(confirm);
    await waitFor(() => expect(POST).toHaveBeenCalled());
    expect(POST.mock.calls[0][1].body).toMatchObject({ decision: "reject", comment: "提示词不完整", version: 7 });
  });
});
