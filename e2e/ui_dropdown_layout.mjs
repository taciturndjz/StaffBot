// 浏览器版式冒烟：注册页「所属分组」下拉必须与 /teams 一一对应且不重叠。
//
// 为什么要浏览器：jsdom 没有排版引擎，"两行内容塞进 30px 定高 → 选项互相重叠、看起来像三个同名项"
// 这类 bug 只有真实几何才能抓到（曾在截图里表现为「研发一组」重复三次）。
//
// 零依赖：Node ≥22 自带 WebSocket + fetch，直接说 CDP；用本机已装 Chrome，不下载 Playwright 浏览器。
// 前置：PG + control-plane + Vite 已起（npm --prefix web run dev）。
// 用法：node e2e/ui_dropdown_layout.mjs        （SB_WEB_URL / SB_CHROME 可覆盖）
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const WEB = process.env.SB_WEB_URL ?? "http://localhost:5273";
const CHROME = process.env.SB_CHROME ?? "C:/Program Files/Google/Chrome/Application/chrome.exe";
const PORT = Number(process.env.SB_CDP_PORT ?? 9333);

const profile = mkdtempSync(join(tmpdir(), "sb-ui-"));
const chrome = spawn(CHROME, [
  "--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check",
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${profile}`, "about:blank",
], { stdio: "ignore" });

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** 极简 CDP：一个 ws 连接 + 自增 id 请求/响应。 */
async function cdp(wsUrl) {
  const ws = new WebSocket(wsUrl);
  await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
  let id = 0;
  const waiters = new Map();
  ws.onmessage = (e) => {
    const m = JSON.parse(e.data);
    const w = waiters.get(m.id);
    if (w) { waiters.delete(m.id); m.error ? w.rej(new Error(JSON.stringify(m.error))) : w.res(m.result); }
  };
  const send = (method, params = {}) => new Promise((res, rej) => {
    const i = ++id;
    waiters.set(i, { res, rej });
    ws.send(JSON.stringify({ id: i, method, params }));
  });
  return { send, close: () => ws.close() };
}

async function pageTarget() {
  for (let i = 0; i < 60; i++) {
    try {
      const r = await fetch(`http://127.0.0.1:${PORT}/json/new?about:blank`, { method: "PUT" });
      if (r.ok) return (await r.json()).webSocketDebuggerUrl;
    } catch { /* chrome 还没起来 */ }
    await sleep(250);
  }
  throw new Error(`Chrome 未就绪（${CHROME}）；用 SB_CHROME 指定路径`);
}

/** 在页面里跑一段 async 函数体，返回其返回值。 */
async function evalIn(pg, body) {
  const r = await pg.send("Runtime.evaluate", {
    expression: `(async () => { ${body} })()`,
    awaitPromise: true, returnByValue: true,
  });
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description ?? "page error");
  return r.result.value;
}

const checks = [];
const ok = (name, extra = "") => checks.push(`  PASS  ${name}${extra ? "  " + extra : ""}`);
const bad = (name, extra) => checks.push(`  FAIL  ${name}  ${extra}`);

let pg, code = 1;
try {
  pg = await cdp(await pageTarget());
  await pg.send("Page.enable");
  await pg.send("Page.navigate", { url: `${WEB}/#/agents` });
  await sleep(2500);

  // 清掉本地 token（避免沿用旧会话）→ 落到注册页
  const teams = await evalIn(pg, `
    localStorage.removeItem("sb_token");
    const r = await fetch("/api/console/v1/teams");
    const t = await r.json();
    location.hash = "#/agents"; location.reload();
    return t.map(x => x.name);`);
  await sleep(2500);

  const boxes = await evalIn(pg, `
    const byText = (sel, txt) => [...document.querySelectorAll(sel)].find(e => e.textContent.trim() === txt);
    byText("button, .auth-seg button", "注册账号")?.click();
    await new Promise(r => setTimeout(r, 400));
    const inp = document.querySelector('input[placeholder^="搜索或下拉"]');
    if (!inp) return { error: "注册页找不到「所属分组」下拉（页面没渲染？）" };
    inp.focus(); inp.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
    await new Promise(r => setTimeout(r, 400));
    const opts = [...document.querySelectorAll(".combo-opt")];
    return { n: opts.length, rows: opts.map(o => {
      const r = o.getBoundingClientRect();
      const nm = o.querySelector(".nm").getBoundingClientRect();
      return { label: (o.querySelector(".nm")?.textContent ?? "").trim(), top: Math.round(r.top), bottom: Math.round(r.bottom), h: Math.round(r.height), nmBottom: Math.round(nm.bottom) };
    }) };`);

  if (boxes.error) {
    bad("下拉可打开", boxes.error);
  } else {
    const rows = boxes.rows;
    rows.length === teams.length
      ? ok("选项数 = /teams 团队数", `${rows.length}/${teams.length}`)
      : bad("选项数 = /teams 团队数", `${rows.length}≠${teams.length}`);

    const labels = rows.map((r) => r.label);
    const uniq = new Set(labels);
    uniq.size === labels.length
      ? ok("选项标签互不重复", labels.join(" / "))
      : bad("选项标签互不重复", labels.join(" / "));

    labels.every((l) => teams.some((t) => l.startsWith(t)))
      ? ok("每个选项都能对上真实团队名")
      : bad("每个选项都能对上真实团队名", labels.join(" / "));

    const overlap = rows.slice(1).filter((r, i) => r.top < rows[i].bottom - 1);
    overlap.length === 0
      ? ok("相邻选项不重叠", rows.map((r) => `${r.h}px`).join(" "))
      : bad("相邻选项不重叠", `重叠 ${overlap.length} 处：${JSON.stringify(rows)}`);

    // 内容溢出：.nm（名称+描述两行）的底边一旦越过选项底边，就会盖到下一个选项上——
    // 定高 30px 的经典症状（实测 30px 时 nm 高 42px，相邻项看似同名）。
    const bleed = rows.filter((r) => r.nmBottom > r.bottom + 1);
    bleed.length === 0 ? ok("选项内容不溢出到下一行") :
      bad("选项内容不溢出到下一行", `${bleed.length} 行溢出：${bleed.map((r) => `nm${r.nmBottom - r.bottom}px`).join(",")}`);

    // 两行内容（名称 + 描述）的行高必须容纳两行，30px 定高会在这里被抓住。
    const tooShort = rows.filter((r) => r.h < 40);
    tooShort.length === 0 ? ok("行高容纳两行内容", `min=${Math.min(...rows.map((r) => r.h))}px`) :
      bad("行高容纳两行内容", `过矮 ${tooShort.length} 行：${tooShort.map((r) => r.h + "px").join(",")}`);
  }

  code = checks.some((c) => c.startsWith("  FAIL")) ? 1 : 0;
} catch (e) {
  checks.push(`  FAIL  ${e.message}`);
} finally {
  pg?.close();
  chrome.kill("SIGKILL");
  try { rmSync(profile, { recursive: true, force: true }); } catch { /* windows 文件占用，忽略 */ }
}

console.log(checks.join("\n"));
console.log(code === 0 ? "== UI SMOKE PASS ==" : "== UI SMOKE FAIL ==");
process.exit(code);
