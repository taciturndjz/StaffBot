// 路由纯函数的回归检查：node --experimental-strip-types web/src/route-path.check.mjs
// 断言两件事：① 每个页面只对应一个规范地址；② 旧链接/脏写法都能收敛到同一地址。
import assert from "node:assert/strict";
import { fromHash, normalizePath, toHash } from "./route-path.ts";

const cases = [
  // [输入 hash, 期望 kind, 期望规范 hash]
  ["#/agents", "plaza", "#/agents"],
  ["#/agents/", "plaza", "#/agents"],
  ["#/AGENTS", "plaza", "#/agents"],
  ["#/agents//mine", "mine", "#/agents/mine"],
  ["#/mine", "mine", "#/agents/mine"], // 旧短链
  ["#/agents/new", "create", "#/agents/new"],
  ["#/create", "create", "#/agents/new"], // 旧短链
  ["#/approvals", "approvals", "#/approvals"],
  ["#/approvals/publish", "approvals", "#/approvals"],
  ["#/approvals/runtime", "approvals", "#/approvals/runtime"],
  ["#/approvals/handled", "approvals", "#/approvals/handled"],
  ["#/approvals/mine", "my-approvals", "#/me/approvals"], // 旧位置
  ["#/me", "my-memories", "#/me/memories"],
  ["#/me/permissions", "my-memories", "#/me/memories"], // 旧「我的权限」入口
  ["#/admin/agents", "admin-agents", "#/admin/agents"],
  ["#/governance", "admin-agents", "#/admin/agents"],
  ["#/admin/members", "members", "#/admin/members"],
  ["#/members", "members", "#/admin/members"],
  ["#/models", "models", "#/admin/models"],
  ["#/channels", "channels", "#/admin/channels"],
  ["#/audit", "audit", "#/admin/audit"],
  ["#/schedules", "plaza", "#/agents/schedules"], // 旧入口 → 集市里的定时任务页签
  ["#/agents/schedules", "plaza", "#/agents/schedules"],
  ["#/me/models", "my-models", "#/me/models"],
  ["#/me/api", "my-models", "#/me/models"], // 旧别名
  ["#/no-such-page", "plaza", "#/agents"], // 未知路径回落，不留在脏地址
  ["", "plaza", "#/agents"],
];

for (const [input, kind, canonical] of cases) {
  const page = fromHash(input);
  assert.equal(page.kind, kind, `fromHash(${JSON.stringify(input)}) kind`);
  assert.equal(toHash(page), canonical, `toHash(fromHash(${JSON.stringify(input)}))`);
}

// 详情：ID 保留大小写，from 归一（all → governance），未知 from 视为 mine。
{
  const id = "01A1F4A3-E8BF-7000-8000-000000000001";
  const p = fromHash(`#/agents/${encodeURIComponent(id)}?from=all`);
  assert.deepEqual(p, { kind: "detail", id, from: "governance" });
  assert.equal(toHash(p), `#/agents/${encodeURIComponent(id)}?from=governance`);
  assert.equal(fromHash("#/agents/x1").from, "mine");
  assert.equal(fromHash("#/agents/x1?from=plaza").from, "plaza");
}

// 已删除页面（Workflow / 设备 / 对象存储）回落到广场，不 404。
{
  assert.equal(fromHash("#/workflows").kind, "plaza");
  assert.equal(fromHash("#/me/devices").kind, "plaza");
  assert.equal(fromHash("#/admin/storage").kind, "plaza");
}

assert.equal(normalizePath("/agents///"), "/agents");
assert.equal(normalizePath("/ADMIN/Members/"), "/ADMIN/Members"); // 段内大小写保留，规范形式由 toHash 给
assert.equal(toHash(fromHash("#/ADMIN/Members/")), "#/admin/members");

console.log(`route-path: ${cases.length + 14} assertions passed`);
