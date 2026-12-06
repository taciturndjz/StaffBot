import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errText } from "../api/client";
import { qk, unwrap } from "../api/queries";
import { useSession } from "../session";
import { Approve, Eye, EyeOff, Mark } from "../ui/icons";
import { Combobox, ErrBar, Req } from "../ui/kit";

type Mode = "login" | "register";

const DEMO = [
  { role: "企业管理员", cls: "ea", email: "admin@staffbot.dev", password: "Admin@123456", desc: "全局治理与所有权限开关" },
  { role: "团队管理员", cls: "", email: "leader@staffbot.dev", password: "Leader@123456", desc: "团队审批与下属开关管理" },
  { role: "普通成员", cls: "", email: "member@staffbot.dev", password: "Member@123456", desc: "创建 Agent · 无权操作自动提审" },
];

export function LoginPage() {
  const { enter } = useSession();
  const [mode, setMode] = useState<Mode>("login");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [name, setName] = useState("");
  const [team, setTeam] = useState("");
  // 注册页未登录也要能拉分组：GET /teams 挂公开路由，无需 JWT。
  const teams = useQuery({ queryKey: qk.teams, queryFn: async () => unwrap(await api.GET("/teams")) });
  const teamOptions = (teams.data ?? []).map((t) => ({ value: t.name ?? "", label: t.name ?? "", count: t.member_count, sub: t.description }));
  const [show, setShow] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setError("");
    const res = mode === "login"
      ? await api.POST("/auth/login", { body: { email: email.trim(), password } })
      : await api.POST("/auth/register", { body: { email: email.trim(), password, display_name: name.trim(), team_name: team || undefined } });
    setBusy(false);
    if (res.error || !res.data) {
      setError(errText(res.error));
      return;
    }
    enter(res.data);
  };

  const fill = (d: (typeof DEMO)[number]) => {
    setMode("login");
    setEmail(d.email);
    setPassword(d.password);
    setError("");
  };

  return (
    <div className="auth-shell">
      <aside className="auth-showcase">
        <InkGlow />
        <div className="auth-brand">
          <span className="mark-tile"><Mark size={18} /></span>
          <span>StaffBot</span>
          <span className="tag">Enterprise</span>
        </div>

        <div className="auth-pitch">
          <h2>企业级多 IM<br />Agent 协作平台</h2>
          <p>统一编排 AI Agent、精细化功能权限开关与分级审批闭环，安全直连飞书、钉钉与企业 Webhook。</p>

          <div className="auth-preview" aria-hidden="true">
            <div className="pv-top">
              <span className="dots"><i /><i /><i /></span>
              <span>工作台 / 运维值守 Agent</span>
              <span className="pv-live"><i />飞书 · 钉钉 · Webhook 在线</span>
            </div>
            <div className="pv-row">
              <span className="grow">工单助手 Agent</span>
              <span className="pv-pill">已上线</span>
              <span className="pv-pill grey">飞书群组</span>
            </div>
            <div className="pv-row">
              <span className="grow">权限开关 · 直接发布上线</span>
              <span className="pv-switch" />
              <span className="pv-pill grey">未开通转直属审批</span>
            </div>
            <div className="pv-row">
              <span className="grow">发布审批单 #A-104</span>
              <span className="pv-pill">直属 Leader 已批准</span>
            </div>
          </div>

          <div className="auth-points">
            <span>三层角色治理</span>
            <span>权限开关秒级生效</span>
            <span>全链路审计留痕</span>
          </div>
        </div>

        <div className="auth-foot">单入口身份认证 · 权限按企业管理员与团队策略实时生效</div>
      </aside>

      <main className="auth-panel">
        <div className="auth-form">
          <div>
            <h1>{mode === "login" ? "登录工作台" : "创建企业账号"}</h1>
            <p className="sub">
              {mode === "login"
                ? "输入企业邮箱与密码，系统将按您的角色与权限自动载入功能。"
                : "新注册账号默认为普通成员，可创建个人 Agent 并按流程提审上线。"}
            </p>
          </div>

          <div className="auth-seg" role="tablist">
            <button type="button" role="tab" aria-selected={mode === "login"} className={mode === "login" ? "on" : ""}
              onClick={() => { setMode("login"); setError(""); }}>账号登录</button>
            <button type="button" role="tab" aria-selected={mode === "register"} className={mode === "register" ? "on" : ""}
              onClick={() => { setMode("register"); setError(""); }}>注册账号</button>
          </div>

          <form className="auth-fields" onSubmit={submit}>
            {mode === "register" && (
              <>
                <div className="auth-field">
                  <label htmlFor="af-name">真实姓名 <Req /></label>
                  <input id="af-name" className="auth-inp" value={name} onChange={(e) => setName(e.target.value)}
                    placeholder="请输入真实姓名" autoComplete="name" maxLength={30} />
                  <span className="hint">2–30 字；用于审批流程、团队协作与安全审计留痕，注册后改名需提交上级审批。</span>
                </div>
                <div className="auth-field">
                  <label>所属分组</label>
                  <Combobox
                    value={team}
                    options={teamOptions}
                    canCreate={false}
                    placeholder="搜索或下拉选择分组…"
                    emptyText="还没有可选分组（可先不选，注册后由管理员分配）"
                    onChange={setTeam}
                  />
                  <span className="hint">只能选择管理员已创建的标准分组，避免出现随意填写的团队名。</span>
                </div>
              </>
            )}
            <div className="auth-field">
              <label htmlFor="af-email">企业邮箱 <Req /></label>
              <input id="af-email" className="auth-inp" type="email" required value={email}
                onChange={(e) => setEmail(e.target.value)} placeholder="name@company.com"
                autoComplete="username" spellCheck={false} autoFocus />
            </div>
            <div className="auth-field">
              <label htmlFor="af-pw">密码 <Req /></label>
              <div className="auth-pw">
                <input id="af-pw" className="auth-inp" type={show ? "text" : "password"} required value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder={mode === "register" ? "至少 8 位" : "输入登录密码"}
                  autoComplete={mode === "register" ? "new-password" : "current-password"} />
                <button type="button" className="eye" onClick={() => setShow((s) => !s)}
                  aria-label={show ? "隐藏密码" : "显示密码"} title={show ? "隐藏密码" : "显示密码"}>
                  {show ? <EyeOff size={14} /> : <Eye size={14} />}
                </button>
              </div>
            </div>

            <ErrBar text={error} onClose={() => setError("")} />

            <button type="submit" className="auth-submit" disabled={busy}>
              {busy ? <span className="spin" /> : <Approve size={15} />}
              {mode === "login" ? "登录工作台" : "创建账号并进入"}
            </button>
          </form>

          <details className="auth-demo">
            <summary>快速填入演示账号（企业管理员 / 团队管理员 / 普通成员）</summary>
            <div className="picks">
              {DEMO.map((d) => (
                <button key={d.email} type="button" className="demo-pick" onClick={() => fill(d)} title={d.desc}>
                  <span className={"role " + d.cls}>{d.role}</span>
                  <span className="mail">{d.email}</span>
                  <span className="go">填入</span>
                </button>
              ))}
            </div>
          </details>
        </div>
      </main>
    </div>
  );
}

/**
 * 极光流纱 + 星芒网格感应画布：
 * 1. 背景三道斜向极光柔波（鸢尾靛 / 紫兰 / 冰川青）随时间与指针引力缓缓呼吸起伏，告别廉价单圆斑；
 * 2. 指针周围 32px 工程网格线与交点星芒随距离平滑点亮并带微视差；
 * 3. 移动时拉出能量归一化的丝滑彗星尾迹（静止时不叠加刺眼亮团，快速移动紧耦合不脱节，跨右界不回弹）。
 */
function InkGlow() {
  const canvasRef = useRef<HTMLCanvasElement>(null);

  useEffect(() => {
    const canvas = canvasRef.current;
    const panel = canvas?.parentElement?.parentElement;
    if (!canvas || !panel) return;
    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    let w = Math.max(1, panel.clientWidth);
    let h = Math.max(1, panel.clientHeight);
    let dpr = Math.min(window.devicePixelRatio || 1, 2);

    const syncSize = () => {
      w = Math.max(1, panel.clientWidth);
      h = Math.max(1, panel.clientHeight);
      dpr = Math.min(window.devicePixelRatio || 1, 2);
      canvas.width = Math.max(1, Math.round(w * dpr));
      canvas.height = Math.max(1, Math.round(h * dpr));
    };
    syncSize();
    const ro = new ResizeObserver(syncSize);
    ro.observe(panel);

    let hasPointer = false;
    let mx = w * 0.62;
    let my = h * 0.34;

    const onMove = (e: PointerEvent) => {
      const r = panel.getBoundingClientRect();
      hasPointer = true;
      const pad = 24;
      mx = Math.min(Math.max(e.clientX - r.left, pad), Math.max(pad, r.width - pad));
      my = Math.min(Math.max(e.clientY - r.top, pad), Math.max(pad, r.height - pad));
    };
    window.addEventListener("pointermove", onMove, { passive: true });

    // 紧耦合流光轨迹节点（距离归一化：静止时不堆叠发白，移动时自然舒展成彗尾）
    const N = 12;
    const nodes = Array.from({ length: N }, () => ({ x: mx, y: my }));

    let raf = 0;
    let last = performance.now();

    const render = (now: number) => {
      const dt = Math.min(0.05, Math.max(0.001, (now - last) / 1000));
      last = now;
      if (w > 16 && h > 16) {
        const t = now * 0.001;
        const tx = hasPointer ? mx : w * (0.56 + 0.22 * Math.sin(t * 0.42));
        const ty = hasPointer ? my : h * (0.38 + 0.18 * Math.cos(t * 0.33));

        const kHead = 1 - Math.exp(-10 * dt);
        nodes[0].x += (tx - nodes[0].x) * kHead;
        nodes[0].y += (ty - nodes[0].y) * kHead;

        const kTrail = 1 - Math.exp(-15 * dt);
        const maxGap = 26;
        for (let i = 1; i < N; i++) {
          const prev = nodes[i - 1];
          const cur = nodes[i];
          cur.x += (prev.x - cur.x) * kTrail;
          cur.y += (prev.y - cur.y) * kTrail;
          const dx = cur.x - prev.x;
          const dy = cur.y - prev.y;
          const dist = Math.hypot(dx, dy);
          if (dist > maxGap) {
            cur.x = prev.x + (dx / dist) * maxGap;
            cur.y = prev.y + (dy / dist) * maxGap;
          }
        }

        const hx = nodes[0].x;
        const hy = nodes[0].y;

        ctx.save();
        ctx.scale(dpr, dpr);
        ctx.clearRect(0, 0, w, h);
        ctx.globalCompositeOperation = "screen";

        // 1. 指针流光尾迹（仅在移动拉开距离时显现柔光彗尾，静止时不叠加）
        for (let i = N - 1; i >= 1; i--) {
          const n = nodes[i];
          const spread = Math.min(1, Math.hypot(n.x - hx, n.y - hy) / 70);
          if (spread < 0.04) continue;
          const ratio = 1 - i / N;
          const rad = 75 + ratio * 110;
          const alpha = spread * ratio * 0.11;
          const tg = ctx.createRadialGradient(n.x, n.y, 0, n.x, n.y, rad);
          tg.addColorStop(0, `rgba(129, 140, 248, ${alpha.toFixed(4)})`);
          tg.addColorStop(0.5, `rgba(99, 102, 241, ${(alpha * 0.4).toFixed(4)})`);
          tg.addColorStop(1, "rgba(138, 92, 245, 0)");
          ctx.fillStyle = tg;
          ctx.beginPath();
          ctx.arc(n.x, n.y, rad, 0, Math.PI * 2);
          ctx.fill();
        }

        // 2. 指针主柔光场（仅跟随鼠标位置）
        const mainR = 300;
        const mg = ctx.createRadialGradient(hx, hy, 0, hx, hy, mainR);
        mg.addColorStop(0, "rgba(165, 180, 252, 0.22)");
        mg.addColorStop(0.30, "rgba(99, 102, 241, 0.14)");
        mg.addColorStop(0.64, "rgba(138, 92, 245, 0.05)");
        mg.addColorStop(1, "rgba(138, 92, 245, 0)");
        ctx.fillStyle = mg;
        ctx.beginPath();
        ctx.arc(hx, hy, mainR, 0, Math.PI * 2);
        ctx.fill();

        // 3. 指针邻域 32px 网格线感应漫射 + 网格交点星芒
        const GRID = 32;
        const gridR = 230;
        const x0 = Math.max(GRID, Math.floor((hx - gridR) / GRID) * GRID);
        const x1 = Math.min(w - GRID, Math.ceil((hx + gridR) / GRID) * GRID);
        const y0 = Math.max(GRID, Math.floor((hy - gridR) / GRID) * GRID);
        const y1 = Math.min(h - GRID, Math.ceil((hy + gridR) / GRID) * GRID);

        const lg = ctx.createRadialGradient(hx, hy, 0, hx, hy, gridR);
        lg.addColorStop(0, "rgba(165, 180, 252, 0.24)");
        lg.addColorStop(0.55, "rgba(129, 140, 248, 0.08)");
        lg.addColorStop(1, "rgba(129, 140, 248, 0)");
        ctx.strokeStyle = lg;
        ctx.lineWidth = 1;
        ctx.beginPath();
        for (let gx = x0; gx <= x1; gx += GRID) {
          ctx.moveTo(gx, Math.max(0, hy - gridR));
          ctx.lineTo(gx, Math.min(h, hy + gridR));
        }
        for (let gy = y0; gy <= y1; gy += GRID) {
          ctx.moveTo(Math.max(0, hx - gridR), gy);
          ctx.lineTo(Math.min(w, hx + gridR), gy);
        }
        ctx.stroke();

        for (let gx = x0; gx <= x1; gx += GRID) {
          for (let gy = y0; gy <= y1; gy += GRID) {
            const d = Math.hypot(gx - hx, gy - hy);
            if (d >= gridR) continue;
            const f = Math.pow(1 - d / gridR, 2);
            ctx.fillStyle = `rgba(224, 231, 255, ${(f * 0.55).toFixed(3)})`;
            ctx.beginPath();
            ctx.arc(gx, gy, 1.1 + f * 0.9, 0, Math.PI * 2);
            ctx.fill();
          }
        }

        ctx.restore();
      }
      if (!reduce) raf = requestAnimationFrame(render);
    };

    if (reduce) {
      render(performance.now());
    } else {
      raf = requestAnimationFrame(render);
    }

    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
      window.removeEventListener("pointermove", onMove);
    };
  }, []);

  return (
    <div className="ink-glow" aria-hidden="true">
      <canvas ref={canvasRef} />
    </div>
  );
}
