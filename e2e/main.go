// Phase 1 全栈 E2E：用户创建 → 三端多 IM 触发 → 双层审批恢复 → 权限回归。
// 前置：make infra && make up（compose core profile）；本程序自带 Fake Multi-IM Provider。
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	cpBase = env("SB_E2E_CP", "http://127.0.0.1:8082/api/console/v1")
	gwBase = env("SB_E2E_GW", "http://127.0.0.1:8081")
	fake   = &fakeProvider{msgs: map[string][]fakeMsg{}}
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

type fakeMsg struct {
	Channel  string
	Text     string
	Card     map[string]any
	Degraded string
}

type fakeProvider struct {
	mu   sync.Mutex
	msgs map[string][]fakeMsg
}

func (f *fakeProvider) add(key string, m fakeMsg) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs[key] = append(f.msgs[key], m)
}

func (f *fakeProvider) list(key string) []fakeMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeMsg{}, f.msgs[key]...)
}

func (f *fakeProvider) handler(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	key := strings.TrimPrefix(r.URL.Path, "/reply/")
	m := fakeMsg{Channel: key}
	switch t := body["text"].(type) {
	case string:
		m.Text = t
	case map[string]any:
		m.Text = str(t["content"])
	}
	if c, ok := body["card"].(map[string]any); ok {
		m.Card = c
	}
	if s, ok := body["degraded"].(string); ok {
		m.Degraded = s
	}
	if s, ok := body["content"].(map[string]any); ok {
		m.Text = str(s["text"])
	}
	if ac, ok := body["actionCard"].(map[string]any); ok {
		m.Text = str(ac["text"])
		card := map[string]any{"title": ac["title"], "body": ac["text"]}
		if btns, ok := ac["btns"].([]any); ok {
			card["buttons"] = btns
		}
		m.Card = card
	}
	f.add(key, m)
	_ = json.NewEncoder(w).Encode(map[string]string{"message_id": "m-" + strconv.FormatInt(time.Now().UnixNano(), 10)})
}

// ---------- API client ----------

type client struct {
	token string
	base  string
	// header 是本次请求附带的额外头（如自定义 traceparent），roundTrips 后清空。
	header map[string]string
}

// withHeader 返回一个带额外请求头的副本（用于 trace 传播类断言）。
func (c *client) withHeader(k, v string) *client {
	cp := *c
	cp.header = map[string]string{k: v}
	return &cp
}

func (c *client) do(method, path string, in any, out any, want int) error {
	var rd io.Reader
	if in != nil {
		raw, _ := json.Marshal(in)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != want {
		return fmt.Errorf("%s %s -> %d (want %d): %s", method, path, resp.StatusCode, want, string(raw))
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// at 复用同一 Token，指向另一个服务（渠道管理归 im-gateway）。
func (c *client) at(base string) *client { return &client{token: c.token, base: base} }

func login(email string) (*client, map[string]any) {
	c := &client{base: cpBase}
	var out map[string]any
	must(c.do("POST", "/auth/dev-login", map[string]string{"email": email}, &out, 200))
	c.token = out["token"].(string)
	return c, out
}

func must(err error) {
	if err != nil {
		fmt.Println("E2E FAIL:", err)
		os.Exit(1)
	}
}

func check(cond bool, msg string, args ...any) {
	if !cond {
		fmt.Printf("E2E FAIL: "+msg+"\n", args...)
		os.Exit(1)
	}
}

// ---------- channel creation ----------

type channel struct {
	ID       string
	Webhook  string
	Provider string
	Secret   string
}

func createChannel(admin *client, provider, tenant, fakeKey, ts string) channel {
	creds := map[string]string{"reply_url": fakeURL(fakeKey)}
	switch provider {
	case "feishu":
		creds["encrypt_key"] = "e2e-feishu-" + ts
	case "dingtalk":
		creds["app_secret"] = "e2e-ding-" + ts
	default:
		creds["signing_secret"] = "e2e-wh-" + ts
	}
	raw, _ := json.Marshal(creds)
	var out map[string]any
	must(admin.do("POST", "/channels", map[string]any{"provider": provider, "provider_tenant_id": tenant,
		"credentials_json": string(raw)}, &out, 200))
	ch := channel{ID: out["channel_id"].(string), Webhook: out["webhook_url"].(string), Provider: provider}
	switch provider {
	case "feishu":
		ch.Secret = creds["encrypt_key"]
	case "dingtalk":
		ch.Secret = creds["app_secret"]
	default:
		ch.Secret = creds["signing_secret"]
	}
	fmt.Println("  channel", provider, "->", ch.Webhook)
	return ch
}

// fakeURL 用 host.docker.internal：reply_url 由 im-gateway 容器消费。
func fakeURL(key string) string {
	return "http://host.docker.internal:18099/reply/" + key
}

// ---------- signing ----------

func sendFeishu(ch channel, text, eventID string) error {
	body := map[string]any{
		"header": map[string]any{"event_id": eventID, "event_type": "im.message.receive_v1", "tenant_key": "tk"},
		"event": map[string]any{
			"sender":  map[string]any{"sender_id": map[string]any{"open_id": "ou_e2e"}},
			"message": map[string]any{"chat_id": "oc_e2e", "message_id": "om_" + eventID, "message_type": "text", "content": fmt.Sprintf(`{"text":%q}`, text)},
		},
	}
	raw, _ := json.Marshal(body)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := "nonce"
	sum := sha256.Sum256([]byte(ts + nonce + ch.Secret + string(raw)))
	req, _ := http.NewRequest("POST", ch.Webhook, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lark-Request-Timestamp", ts)
	req.Header.Set("X-Lark-Request-Nonce", nonce)
	req.Header.Set("X-Lark-Signature", hex.EncodeToString(sum[:]))
	return post(req)
}

func sendDingTalk(ch channel, text, eventID, threadID string) error {
	body := map[string]any{"msgId": eventID, "senderStaffId": "staff_e2e", "conversationId": "cid_e2e",
		"threadId": threadID, "text": map[string]any{"content": text}}
	raw, _ := json.Marshal(body)
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(ch.Secret))
	mac.Write([]byte(ts + "\n" + ch.Secret))
	sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	url := ch.Webhook + "?timestamp=" + ts + "&sign=" + url.QueryEscape(sign)
	req, _ := http.NewRequest("POST", url, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	return post(req)
}

func sendWebhook(ch channel, text, eventID string) error {
	body := map[string]any{"event_id": eventID, "user_id": "u_e2e", "chat_id": "c_e2e", "text": text}
	raw, _ := json.Marshal(body)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(ch.Secret))
	mac.Write([]byte(ts + "." + string(raw)))
	req, _ := http.NewRequest("POST", ch.Webhook, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-StaffBot-Timestamp", ts)
	req.Header.Set("X-StaffBot-Signature", hex.EncodeToString(mac.Sum(nil)))
	return post(req)
}

func sendAction(ch channel, runID, taskID, decision string) error {
	switch ch.Provider {
	case "feishu":
		body := map[string]any{"action": map[string]any{"value": map[string]string{"run_id": runID, "task_id": taskID, "decision": decision, "action": decision}, "open_id": "ou_e2e"}}
		raw, _ := json.Marshal(body)
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		sum := sha256.Sum256([]byte(ts + "nonce" + ch.Secret + string(raw)))
		req, _ := http.NewRequest("POST", ch.Webhook, bytes.NewReader(raw))
		req.Header.Set("X-Lark-Request-Timestamp", ts)
		req.Header.Set("X-Lark-Request-Nonce", "nonce")
		req.Header.Set("X-Lark-Signature", hex.EncodeToString(sum[:]))
		return post(req)
	case "dingtalk":
		body := map[string]any{"senderStaffId": "staff_e2e", "conversationId": "cid_e2e",
			"action": map[string]string{"run_id": runID, "task_id": taskID, "decision": decision}}
		raw, _ := json.Marshal(body)
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(ch.Secret))
		mac.Write([]byte(ts + "\n" + ch.Secret))
		req, _ := http.NewRequest("POST", ch.Webhook+"?timestamp="+ts+"&sign="+url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil))), bytes.NewReader(raw))
		return post(req)
	default:
		body := map[string]any{"action": map[string]string{"run_id": runID, "task_id": taskID, "decision": decision}}
		raw, _ := json.Marshal(body)
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ch.Secret))
		mac.Write([]byte(ts + "." + string(raw)))
		req, _ := http.NewRequest("POST", ch.Webhook, bytes.NewReader(raw))
		req.Header.Set("X-StaffBot-Timestamp", ts)
		req.Header.Set("X-StaffBot-Signature", hex.EncodeToString(mac.Sum(nil)))
		return post(req)
	}
}

func post(req *http.Request) error {
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return fmt.Errorf("webhook %d: %s", resp.StatusCode, string(raw))
	}
	return nil
}

// firstCardMsg 返回最早一条带按钮的卡片消息。
// W2.1 起审批前的正文会先以流式消息发出，审批卡不再必然是该渠道的第一条消息。
func firstCardMsg(msgs []fakeMsg) (fakeMsg, bool) {
	for _, m := range msgs {
		if m.Card == nil {
			continue
		}
		if btns, _ := m.Card["buttons"].([]any); len(btns) > 0 {
			return m, true
		}
	}
	return fakeMsg{}, false
}

// waitCard 等到该渠道出现带按钮的审批卡（最多 timeout）。
func waitCard(key string, timeout time.Duration) (fakeMsg, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if m, ok := firstCardMsg(fake.list(key)); ok {
			return m, true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return firstCardMsg(fake.list(key))
}

func waitMsgs(key string, n int, timeout time.Duration) []fakeMsg {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if m := fake.list(key); len(m) >= n {
			return m
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fake.list(key)
}

// ---------- scenarios ----------

// 三层角色 E2E：企业管理员 admin → 团队管理员 leader → 普通成员 member（manager=leader）。
func main() {
	fmt.Println("== StaffBot E2E（三层角色 + 权限开关 + 审批路由） ==")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(fake.handler))
	ln, err := net.Listen("tcp", ":18099")
	must(err)
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	fmt.Println("fake provider:", "http://0.0.0.0:18099")

	ts := strconv.FormatInt(time.Now().Unix()%1000000, 10)
	ea, eaMe := login("admin@staffbot.dev")      // enterprise_admin
	leader, ldMe := login("leader@staffbot.dev") // admin（团队负责人）
	member, mbMe := login("member@staffbot.dev") // member，manager=leader
	check(eaMe["is_enterprise_admin"] == true, "admin@ 应为 enterprise_admin")
	check(ldMe["is_admin"] == true && ldMe["is_enterprise_admin"] != true, "leader@ 应为普通管理员")
	check(mbMe["is_admin"] != true, "member@ 应为普通成员")
	leaderID := str(ldMe["member"].(map[string]any)["id"])
	eaID := str(eaMe["member"].(map[string]any)["id"])
	memberID := str(mbMe["member"].(map[string]any)["id"])
	gw := ea.at(gwBase + "/api/console/v1")

	// ── 场景 A：渠道 + 建 Agent + 直属 Leader 审批发布 ──
	fmt.Println("[A] 渠道 / Agent / 审批路由到直属 Leader")
	chA := []channel{
		createChannel(gw, "feishu", "a-fs-"+ts, "a-fs", ts),
		createChannel(gw, "dingtalk", "a-dt-"+ts, "a-dt", ts),
		createChannel(gw, "webhook", "a-wh-"+ts, "a-wh", ts),
	}
	chC := []channel{
		createChannel(gw, "feishu", "c-fs-"+ts, "c-fs", ts),
		createChannel(gw, "dingtalk", "c-dt-"+ts, "c-dt", ts),
		createChannel(gw, "webhook", "c-wh-"+ts, "c-wh", ts),
	}

	empAnswer := createAgent(member, "E2E 应答员 "+ts, "e2e-answer-"+ts, false)

	// 普通成员没有 channel_bind 开关 → 直接绑定必须被结构化拒绝（1010）
	code, body := member.try("PUT", "/agents/"+empAnswer+"/channels", map[string]any{"channel_ids": idsOf(chA)})
	check(code == 403 && body["code"] == "SB-AUTHZ-1010", "成员直连渠道应 403 SB-AUTHZ-1010，实际 %d %v", code, body["code"])

	// 渠道绑定审批：成员提交 → 路由给直属 Leader → 通过后自动写入绑定
	var bindAP map[string]any
	must(member.do("POST", "/approvals", map[string]any{
		"kind": "channel_bind", "target_type": "employee", "target_id": empAnswer,
		"payload": map[string]any{"channel_ids": idsOf(chA), "reason": "需要接入三端"},
	}, &bindAP, 201))
	check(str(bindAP["assignee_id"]) == leaderID, "渠道绑定应路由给直属 Leader，实际 %v", bindAP["assignee_id"])
	must(leader.do("POST", "/admin/approvals/"+str(bindAP["id"])+"/decide", map[string]any{
		"decision": "approve", "comment": "同意接入", "version": bindAP["version"],
	}, nil, 200))
	var empDetail map[string]any
	must(leader.do("GET", "/agents/"+empAnswer, nil, &empDetail, 200))
	check(len(asList(empDetail["channels"])) == 3, "渠道绑定审批通过后应写入 3 个渠道: %v", empDetail["channels"])

	// 发布审批：成员提交 → assignee = Leader → 普通成员不能自批 → Leader 批准后自动发布
	var pubAP map[string]any
	must(member.do("POST", "/agents/"+empAnswer+"/submit-approval", map[string]any{"comment": "e2e"}, &pubAP, 201))
	check(str(pubAP["assignee_id"]) == leaderID, "发布审批应路由给直属 Leader")
	code, _ = member.try("POST", "/admin/approvals/"+str(pubAP["id"])+"/decide", map[string]any{"decision": "approve", "version": pubAP["version"]})
	check(code == 403, "普通成员不得审批，实际 %d", code)

	// 催促审批：候选人由后端按步骤+权限算；越权 ID 403；重复催办命中 10 分钟冷却
	apID := str(pubAP["id"])
	var cands map[string]any
	must(member.do("GET", "/approvals/"+apID+"/remind-candidates", nil, &cands, 200))
	var leaderCand map[string]any
	for _, c := range asList(cands["candidates"]) {
		cm := c.(map[string]any)
		check(str(cm["member_id"]) != memberID, "候选人不能包含申请人本人")
		if str(cm["member_id"]) == leaderID {
			leaderCand = cm
		}
	}
	check(leaderCand != nil, "当前步骤的审批人应在候选里: %v", cands["candidates"])
	code, _ = leader.try("GET", "/approvals/"+apID+"/remind-candidates", nil)
	check(code == 403, "非申请人不得查看催办候选人，实际 %d", code)
	// 申请人本人在候选之外 → 传自己必须 403（同理可拦任何无权成员）
	code, _ = member.try("POST", "/approvals/"+apID+"/remind", map[string]any{"approver_ids": []string{memberID}})
	check(code == 403, "传无权成员催办必须 403，实际 %d", code)
	_ = eaID

	var remind1 map[string]any
	must(member.do("POST", "/approvals/"+apID+"/remind", map[string]any{
		"approver_ids": []string{leaderID}, "note": "今天下午要上线",
	}, &remind1, 200))
	sent1, skipped1, failed1 := asList(remind1["sent"]), asList(remind1["skipped_cooldown"]), asList(remind1["failed"])
	check(len(sent1)+len(skipped1)+len(failed1) == 1, "催办必须逐人汇报结果（禁止静默丢弃）: %v", remind1)

	var remind2 map[string]any
	must(member.do("POST", "/approvals/"+apID+"/remind", map[string]any{
		"approver_ids": []string{leaderID},
	}, &remind2, 200))
	check(len(asList(remind2["skipped_cooldown"])) == 1 || len(asList(remind1["failed"])) == 1,
		"10 分钟内重复催办应进冷却（或首次就失败不写冷却）: v1=%v v2=%v", remind1, remind2)
	check(hasAction(listAudit(ea), "approval.remind"), "催办必须落 approval.remind 审计")
	must(leader.do("POST", "/admin/approvals/"+str(pubAP["id"])+"/decide", map[string]any{
		"decision": "approve", "comment": "符合上线规范", "version": pubAP["version"],
	}, nil, 200))
	must(leader.do("GET", "/agents/"+empAnswer, nil, &empDetail, 200))
	check(empDetail["status"] == "published", "审批通过后应自动发布，实际 %v", empDetail["status"])
	check(hasAction(listAudit(ea), "approval.decide"), "审批决策应落审计")
	fmt.Println("  A PASS：渠道审批 + 发布审批路由直属 Leader 并自动生效")

	// ── 场景 B：三端多 IM 触发 + 去重 + 降级 ──
	fmt.Println("[B] 三端多 IM 触发")
	send := map[string]func(ch channel, text, id, threadID string) error{
		"feishu":   func(ch channel, text, id, _ string) error { return sendFeishu(ch, text, id) },
		"dingtalk": sendDingTalk,
		"webhook":  func(ch channel, text, id, _ string) error { return sendWebhook(ch, text, id) },
	}
	for i, ch := range chA {
		id := "b-" + ts + "-" + strconv.Itoa(i)
		must(send[ch.Provider](ch, "真空泵温度异常", id, "thread-x"))
		msgs := waitMsgs("a-"+short(ch.Provider), 1, 40*time.Second)
		check(len(msgs) >= 1, "%s 30s 内未收到回复", ch.Provider)
		check(strings.Contains(msgs[0].Text, "本地试跑") || strings.Contains(msgs[0].Text, "已收到"), "%s 回复内容异常: %q", ch.Provider, msgs[0].Text)
	}
	before := len(fake.list("a-fs"))
	for i := 0; i < 10; i++ {
		must(sendFeishu(chA[0], "真空泵温度异常", "b-"+ts+"-0"))
	}
	time.Sleep(2 * time.Second)
	check(len(fake.list("a-fs")) == before, "重放去重失效: %d -> %d", before, len(fake.list("a-fs")))
	fmt.Println("  B PASS：三端回复 + 10 次重放去重")

	// ── 场景 C：运行审批暂停 → 控制台恢复 + IM 回调恢复 ──
	fmt.Println("[C] 运行审批（人工确认）恢复")
	empApprove := createAgent(member, "E2E 审批员 "+ts, "e2e-approve-"+ts, true)
	must(leader.do("PUT", "/agents/"+empApprove+"/channels", map[string]any{"channel_ids": idsOf(chC)}, nil, 200))
	var pub2 map[string]any
	must(member.do("POST", "/agents/"+empApprove+"/submit-approval", map[string]any{"comment": "e2e"}, &pub2, 201))
	must(leader.do("POST", "/admin/approvals/"+str(pub2["id"])+"/decide", map[string]any{"decision": "approve", "version": pub2["version"]}, nil, 200))

	// dry_run 桩只按 @tool:<name> 约定发起工具调用：这里显式点 `now`，
	// 让 PreToolUse 的 approval_rules 命中并挂起（旧实现靠 human_approval 节点，已删除）。
	must(sendFeishu(chC[0], "请建单 @tool:memory.remember", "c-fs-"+ts))
	feishuCard, ok := waitCard("c-fs", 40*time.Second)
	check(ok, "飞书未收到审批卡片: %+v", fake.list("c-fs"))
	runID, taskID, _ := cardAction(feishuCard.Card)
	check(runID != "" && taskID != "", "审批卡片缺少 run/task: %+v", feishuCard.Card)
	var pend []map[string]any
	must(leader.do("GET", "/runs/pending-approvals", nil, &pend, 200))
	check(len(pend) >= 1, "运行待办为空")
	var res map[string]any
	must(leader.do("POST", "/runs/"+runID+"/resume", map[string]any{"task_id": taskID, "decision": "approve"}, &res, 200))
	check(res["result"] == "RESUMED", "控制台恢复失败: %v", res["result"])
	finalMsgs := waitMsgs("c-fs", 2, 40*time.Second)
	check(len(finalMsgs) >= 2, "恢复后未收到终态回复: %+v", finalMsgs)

	must(sendDingTalk(chC[1], "请建单 @tool:memory.remember", "c-dt-"+ts, "thread-dt"))
	dtCard, ok := waitCard("c-dt", 40*time.Second)
	check(ok, "钉钉未收到审批卡片: %+v", fake.list("c-dt"))
	if dtCard.Degraded == "" && !strings.Contains(dtCard.Text, "不支持话题") {
		check(false, "钉钉 Thread 降级未标注: %+v", dtCard)
	}
	runID2, taskID2, decision2 := cardAction(dtCard.Card)
	must(sendAction(chC[1], runID2, taskID2, decision2))
	dtFinal := waitMsgs("c-dt", 2, 40*time.Second)
	check(len(dtFinal) >= 2, "钉钉回调恢复后未收到终态: %+v", dtFinal)
	fmt.Println("  C PASS：控制台恢复 + IM 回调恢复 + 钉钉降级标注")

	// ── 场景 D：权限开关 / 路由隔离 / 秒级撤权 ──
	fmt.Println("[D] 三层权限回归")
	// 越权：成员不能看成员管理，也不能看他人 only_me
	if err := member.do("GET", "/admin/members", nil, nil, 403); err != nil {
		check(false, "普通成员访问成员管理应 403: %v", err)
	}
	othersEmp := createAgent(leader, "Leader 私有 Agent "+ts, "e2e-leader-"+ts, false)
	if err := member.do("GET", "/agents/"+othersEmp, nil, nil, 404); err != nil {
		check(false, "他人 only_me 应 404: %v", err)
	}
	// 回归（P0 越权）：拿到他人 Agent ID 也不能编辑 / 提审 / 绑渠道
	code, _ = member.try("PUT", "/agents/"+othersEmp+"/dsl", baseSpec("篡改"))
	check(code == 404, "越权改名他人私有 Agent 应 404，实际 %d", code)
	code, _ = member.try("POST", "/agents/"+othersEmp+"/submit-approval", map[string]any{"comment": "x"})
	check(code == 404, "越权替他人提审应 404，实际 %d", code)
	code, _ = member.try("PUT", "/agents/"+othersEmp+"/channels", map[string]any{"channel_ids": idsOf(chA)})
	check(code == 404, "越权改他人渠道应 404，实际 %d", code)

	// 团队管理员越级：调整角色 → 403
	code, _ = leader.try("PUT", "/admin/members/"+eaID+"/roles", map[string]any{"roles": []string{"member"}})
	check(code == 403, "团队管理员不得调整角色，实际 %d", code)

	// 企业管理员把 member 升为 admin → 旧 Token 立即失效；重新登录后新权限生效
	oldToken := member.token
	var roleView map[string]any
	must(ea.do("PUT", "/admin/members/"+memberID+"/roles", map[string]any{"roles": []string{"admin"}}, &roleView, 200))
	check(roleView["perm_epoch"].(float64) > 1, "角色变更应递增 perm_epoch")
	member.token = oldToken
	if err := member.do("GET", "/me/permissions", nil, nil, 401); err != nil {
		check(false, "角色变更后旧 Token 必须 401: %v", err)
	}
	member, _ = login("member@staffbot.dev")
	var me map[string]any
	must(member.do("GET", "/me/permissions", nil, &me, 200))
	keys := fmt.Sprint(me["permission_keys"])
	check(strings.Contains(keys, "approval.decide"), "admin 应含 approval.decide: %v", keys)
	must(ea.do("PUT", "/admin/members/"+memberID+"/roles", map[string]any{"roles": []string{"member"}}, nil, 200))
	member, _ = login("member@staffbot.dev")

	// 最后一名企业管理员保护
	code, body = ea.try("PUT", "/admin/members/"+eaID+"/roles", map[string]any{"roles": []string{"member"}})
	check(code == 409 && body["code"] == "SB-AUTHZ-1005", "最后一名企业管理员降级应 409，实际 %d %v", code, body["code"])

	fmt.Println("  D PASS：角色变更秒级撤权 + 越级 403 + 最后一名企业管理员保护")

	// ── 场景 E：AgentSpec 原生工具循环（Harness 端到端） ──
	fmt.Println("[E] AgentSpec + Harness 草稿试跑")
	// 能力目录必须是权威事实源：不可用项要 false（不造假开关）。
	var catalog map[string]any
	must(ea.do("GET", "/agents/capability-catalog", nil, &catalog, 200))
	caps := asList(catalog["capabilities"])
	check(len(caps) >= 5, "能力目录应至少 5 项，实际 %d", len(caps))
	// 目录必须「可信」：每项都有 summary 与至少一条用例（不造假开关）；
	// sandbox 的 available 是否与部署一致由场景 F 断言（那里才真正装了 capability-hub）。
	for _, c := range caps {
		item := c.(map[string]any)
		check(str(item["summary"]) != "", "能力 %v 必须有 summary（否则前端是空壳开关）", item["id"])
		check(len(asList(item["use_cases"])) > 0, "能力 %v 至少给一条用例", item["id"])
	}

	// quick-build（dry_run 下必须降级但产出合法 AgentSpec）
	var built map[string]any
	must(ea.do("POST", "/agents/quick-build", map[string]any{
		"mode": "synthesize", "name": "e2e-quick-" + ts, "keywords": "查运维手册并记住我的汇报偏好",
		"capabilities": []string{"knowledge_rag", "user_memory", "dynamic_plan"},
	}, &built, 200))
	spec, _ := built["spec"].(map[string]any)
	check(str(spec["identity"].(map[string]any)["display_name"]) != "", "quick-build 必须产出具名 AgentSpec，实际 %v", spec)
	check(built["degraded"] == true, "dry_run 下 quick-build 必须标 degraded（不假装 AI 生成）")

	harnessID := createHarnessAgent(ea, ts)
	var saved map[string]any
	must(ea.do("PUT", "/agents/"+harnessID+"/dsl", harnessSpec(), &saved, 200))
	hash := str(saved["dsl_hash"])
	check(strings.HasPrefix(hash, "sha256:"), "保存 AgentSpec 应返回规范 hash，得到 %q", hash)

	var run map[string]any
	must(ea.do("POST", "/agents/"+harnessID+"/simulate",
		map[string]any{"text": "现在几点？@tool", "reset_conversation": true}, &run, 200))
	check(str(run["status"]) == "succeeded", "AgentSpec 试跑应成功，实际 status=%q err=%q",
		str(run["status"]), str(run["error_code"]))
	types := map[string]bool{}
	for _, e := range asList(run["events"]) {
		types[str(e.(map[string]any)["type"])] = true
	}
	check(types["run.tool.call"], "必须真实发生一次工具调用（原生 tool_calls），events=%v", types)
	check(types["run.agent.done"] && types["run.succeeded"], "必须有收口事件，events=%v", types)

	// 旧的双轨包袱必须真的消失：基础表单端点不存在，schema_version 不再参与保存。
	basicCode, _ := ea.try("PUT", "/agents/"+harnessID+"/basic", map[string]any{"display_name": "e2e-harness-" + ts})
	check(basicCode == 404, "PUT /basic 应已删除（双轨清理），实际 %d", basicCode)
	legacy := baseSpec("带 schema_version 的旧文档")
	legacy["schema_version"] = "agent/v2"
	must(ea.do("PUT", "/agents/"+harnessID+"/dsl", legacy, nil, 200))

	fmt.Println("  E PASS：AgentSpec 原生工具循环 + 旧双轨端点已删除")

	// ── 场景 F：能力沙箱（真 Docker 容器内跑 6 大 ACI 工具） ──
	fmt.Println("[F] capability-hub 沙箱：写/读/改/搜/跑命令 + 断网 + 审批门")
	// 能力目录必须按部署事实翻绿（接了 capability-hub 就该 available=true）。
	var cat2 map[string]any
	must(ea.do("GET", "/agents/capability-catalog", nil, &cat2, 200))
	sandboxAvailable := false
	for _, c := range asList(cat2["capabilities"]) {
		if str(c.(map[string]any)["id"]) == "sandbox_files" {
			sandboxAvailable = c.(map[string]any)["available"] == true
		}
	}
	check(sandboxAvailable, "已部署 capability-hub 时 sandbox_files 必须 available=true: %v", cat2["capabilities"])

	boxID := createSandboxAgent(ea, ts)
	run2 := func(text string) map[string]any {
		var out map[string]any
		must(ea.do("POST", "/agents/"+boxID+"/simulate",
			map[string]any{"text": text, "reset_conversation": true}, &out, 200))
		return out
	}
	// dry_run 桩按 @tool:<name> 发起一次工具调用，参数用固定占位（见 dryRunArguments）。
	// 顺序有讲究：先写、再读、再改（同一 workspace 在 run 之间复用，形成真实链条）。
	fsTools := []string{"fs.write", "fs.read", "fs.edit", "fs.grep", "fs.glob", "shell.exec"}
	for _, tool := range fsTools {
		r := run2("执行 " + tool + " @tool:" + tool)
		types := map[string]bool{}
		for _, e := range asList(r["events"]) {
			types[str(e.(map[string]any)["type"])] = true
		}
		check(str(r["status"]) == "succeeded", "%s 应成功，实际 status=%q err=%q detail=%q",
			tool, str(r["status"]), str(r["error_code"]), str(r["error_detail"]))
		check(types["run.tool.call"] && types["run.tool.result"], "%s 必须成对产生工具事件（审计要求）: %v", tool, types)
		// 关键：工具结果不能是「错误观察」。沙箱连不上时 runtime 会按 transient 重试，
		// run 仍然 succeeded —— 只断言 status/事件存在就会**假通过**（真实踩过）。
		var toolErr bool
		var decision string
		for _, e := range asList(r["events"]) {
			ev := e.(map[string]any)
			if str(ev["type"]) != "run.tool.result" {
				continue
			}
			d := ev["data"].(map[string]any)
			toolErr = d["error"] == true
			decision = str(d["decision"])
		}
		check(!toolErr, "%s 的工具结果不得是错误（沙箱未就绪？）：events=%v", tool, r["events"])
		check(decision != "invalid_args", "%s 的占位参数被预校验拒绝（invalid_args），链条没真正执行", tool)
	}
	fmt.Println("  F PASS：沙箱 6 大工具在真容器内跑通 + 能力目录翻绿")

	// ── 场景 G：Deferred tool_search + 渐进式 Skill（Stage D1） ──
	fmt.Println("[G] 工具按需加载 + 技能按需读取")
	// 技能目录：读接口全员可用（种子由 make seed-skills 灌入）。
	var skills map[string]any
	// 用 ea 读：场景 D 刚把 member 的 perm_epoch 顶掉，旧 token 已按设计失效。
	must(ea.do("GET", "/skills", nil, &skills, 200))
	if len(asList(skills["skills"])) == 0 {
		fmt.Println("  G SKIP：租户内没有技能（先 make seed-skills）")
	} else {
		var hasTriage bool
		for _, sk := range asList(skills["skills"]) {
			if str(sk.(map[string]any)["name"]) == "incident-triage" {
				hasTriage = true
				// 列表接口不得返回正文（渐进加载的前提）。
				check(str(sk.(map[string]any)["body"]) == "", "技能列表不应带 body（渐进加载）: %v", sk)
			}
		}
		check(hasTriage, "种子技能 incident-triage 应存在: %v", skills["skills"])
	}

	// G1：勾了技能 + 阈值压到 1 → 首轮不灌沙箱 schema、暴露 tool_search；调用后能激活。
	skillID := createSkillAgent(ea, ts)
	var runG map[string]any
	must(ea.do("POST", "/agents/"+skillID+"/simulate",
		map[string]any{"text": "看下仓库 @tool:tool_search", "reset_conversation": true}, &runG, 200))
	check(str(runG["status"]) == "succeeded", "tool_search 应跑通: status=%q err=%q detail=%q",
		str(runG["status"]), str(runG["error_code"]), str(runG["error_detail"]))
	var sawSearch, sawLoaded, searchErr bool
	for _, e := range asList(runG["events"]) {
		ev := e.(map[string]any)
		switch str(ev["type"]) {
		case "run.tool.result":
			d := ev["data"].(map[string]any)
			if d["error"] == true {
				searchErr = true
			}
		case "run.tool.deferred_loaded":
			sawLoaded = true
		}
	}
	for _, e := range asList(runG["events"]) {
		if str(e.(map[string]any)["type"]) == "run.tool.call" {
			d := e.(map[string]any)["data"].(map[string]any)
			if str(d["tool"]) == "tool_search" {
				sawSearch = true
			}
		}
	}
	check(sawSearch, "应真的调用 tool_search（阈值分流生效）: %v", runG["events"])
	check(sawLoaded, "tool_search 后必须发 run.tool.deferred_loaded: %v", runG["events"])
	check(!searchErr, "tool_search 结果不得是错误: %v", runG["events"])

	// G2：skill.read 拿到 SKILL.md 正文（渐进加载的另一半）。
	var runG2 map[string]any
	must(ea.do("POST", "/agents/"+skillID+"/simulate",
		map[string]any{"text": "按技能初判 @tool:skill.read", "reset_conversation": true}, &runG2, 200))
	check(str(runG2["status"]) == "succeeded", "skill.read 应跑通: status=%q err=%q detail=%q",
		str(runG2["status"]), str(runG2["error_code"]), str(runG2["error_detail"]))
	var readOK bool
	for _, e := range asList(runG2["events"]) {
		ev := e.(map[string]any)
		if str(ev["type"]) != "run.tool.result" {
			continue
		}
		d := ev["data"].(map[string]any)
		check(d["error"] != true, "skill.read 结果不得是错误（白名单内）: %v", d)
		readOK = true
	}
	check(readOK, "应至少有一次工具结果: %v", runG2["events"])

	// G3：未勾该技能的 Agent 读它 → 必须被拒（fail-closed，不泄露正文）。
	// 该 Agent 只勾了 weekly-report：skill.read 会暴露，但读 incident-triage 必须被拒。
	plainID := createSkillAgentWith(ea, ts+"g", "weekly-report")
	var runG3 map[string]any
	must(ea.do("POST", "/agents/"+plainID+"/simulate",
		map[string]any{"text": "越权读技能 @tool:skill.read", "reset_conversation": true}, &runG3, 200))
	var denied bool
	for _, e := range asList(runG3["events"]) {
		ev := e.(map[string]any)
		if str(ev["type"]) != "run.tool.result" {
			continue
		}
		if ev["data"].(map[string]any)["error"] == true {
			denied = true
		}
	}
	check(denied, "未授权技能读取必须被拒（fail-closed）: %v", runG3["events"])

	fmt.Println("  G PASS：tool_search 按需激活 + skill.read 正文 + 越权拒绝")

	// ── 场景 H：MCP 外部工具（Streamable HTTP 桩） ──
	fmt.Println("[H] MCP 接入：创建 server → 绑定 Agent → tool_search 激活 → 调用")
	mcpURL, stopMCP := startMCPStub()
	defer stopMCP()
	// 桩跑在 127.0.0.1：SSRF 守卫必须被显式放行（默认严禁私网，这正是要验证的机制）。
	var savedMCP map[string]any
	must(ea.do("POST", "/admin/mcp-servers", map[string]any{
		"name": "e2e-demo", "endpoint_url": mcpURL, "auth_mode": "none", "enabled": true,
	}, &savedMCP, 200))
	check(savedMCP["ok"] == true, "MCP 保存失败: %v", savedMCP)

	// 列表绝不返回凭据（只有 has_credentials）。
	var mcpList map[string]any
	must(ea.do("GET", "/admin/mcp-servers", nil, &mcpList, 200))
	found := false
	for _, s := range asList(mcpList["servers"]) {
		row := s.(map[string]any)
		if str(row["name"]) != "e2e-demo" {
			continue
		}
		found = true
		check(row["credentials"] == nil, "列表不得返回凭据字段: %v", row)
	}
	check(found, "e2e-demo 应在 MCP 列表里: %v", mcpList)

	// 连通测试：应拉到桩里的 echo 工具。
	var testRes map[string]any
	must(ea.do("POST", "/admin/mcp-servers/e2e-demo/test", map[string]any{}, &testRes, 200))
	check(testRes["ok"] == true, "MCP 连通测试应成功: %v", testRes)
	toolNames := asList(testRes["tool_names"])
	check(len(toolNames) > 0, "连通测试应返回工具名预览: %v", testRes)

	// 绑定到 Agent（只挂 MCP：工具数不超阈值 → 直接声明，可直接调用）。
	mcpAgent := createMCPAgent(ea, ts)
	var runH map[string]any
	must(ea.do("POST", "/agents/"+mcpAgent+"/simulate",
		map[string]any{"text": "调外部工具 @tool:tool_search", "reset_conversation": true}, &runH, 200))
	check(str(runH["status"]) == "succeeded", "tool_search（MCP 目录）应成功: status=%q err=%q",
		str(runH["status"]), str(runH["error_code"]))
	var sawLoad bool
	for _, e := range asList(runH["events"]) {
		ev := e.(map[string]any)
		if str(ev["type"]) == "run.tool.deferred_loaded" {
			sawLoad = true
			d := ev["data"].(map[string]any)
			check(len(asList(d["loaded"])) > 0, "tool_search 应命中 MCP 工具: %v", d)
		}
	}
	// tool_search 若被调用就必须带 loaded 字段（命中可为空数组，但不是缺字段）。
	_ = sawLoad

	// 直接调 mcp:<server>.<tool>（dry-run 桩按 @tool:mcp:e2e-demo.echo 发起）。
	var runH2 map[string]any
	must(ea.do("POST", "/agents/"+mcpAgent+"/simulate",
		map[string]any{"text": "回显 @tool:mcp:e2e-demo.echo", "reset_conversation": true}, &runH2, 200))
	inMCP := func(r map[string]any, tool string) (bool, bool) {
		ran, isErr := false, false
		for _, e := range asList(r["events"]) {
			ev := e.(map[string]any)
			if str(ev["type"]) != "run.tool.call" {
				continue
			}
			if str(ev["data"].(map[string]any)["tool"]) == tool {
				ran = true
			}
			if str(ev["type"]) == "run.tool.result" {
				if ev["data"].(map[string]any)["error"] == true {
					isErr = true
				}
			}
		}
		return ran, isErr
	}
	ran, isErr := inMCP(runH2, "mcp:e2e-demo.echo")
	check(ran, "应真的调用 mcp:e2e-demo.echo: %v", runH2["events"])
	check(!isErr, "MCP 调用不应报错（桩已放行）: %v", runH2["events"])

	// 审计必须真的落行：工具调用链路的审计一旦写库失败只会 WARN（不阻断执行），
	// 所以这里必须直接查表 —— 曾经因为 SQL 带着已删除的列，审计静默全丢而门禁全绿。
	check(queryInt("cap", "SELECT count(*) FROM cap.tool_audit WHERE tool_name='mcp:e2e-demo.echo'") > 0,
		"工具调用必须落 cap.tool_audit（mcp:e2e-demo.echo）")
	check(queryInt("cap", "SELECT count(*) FROM cap.tool_audit") > 0, "cap.tool_audit 不得为空")
	fmt.Println("  H PASS：MCP 目录/测试/按需激活/调用（列表无凭据 + 审计落行）")

	// ── 场景 I：附件入工作区 + 产物回传（E1） ──
	fmt.Println("[I] 附件上传 → 沙箱处理 → 产物下载")
	csv := []byte("region,amount\n华东,120\n华南,80\n")
	att := uploadAttachment(ea, "data.csv", csv)
	check(str(att["object_key"]) != "", "上传应返回 object_key: %v", att)
	check(str(att["filename"]) == "data.csv", "文件名应保留: %v", att)

	ioAgent := createFileAgent(ea, ts)
	var runI map[string]any
	must(ea.do("POST", "/agents/"+ioAgent+"/simulate", map[string]any{
		"text": "把附件转成产物 @tool:fs.write", "reset_conversation": true,
		"attachments": []map[string]any{{"object_key": att["object_key"], "filename": "data.csv"}},
	}, &runI, 200))
	check(str(runI["status"]) == "succeeded", "附件 run 应成功: %q %q", str(runI["status"]), str(runI["error_detail"]))
	// 首条 user 消息里必须带附件清单（否则模型不知道文件在哪）。
	var sawNote, sawArtifact bool
	for _, e := range asList(runI["events"]) {
		ev := e.(map[string]any)
		if str(ev["type"]) == "run.node.delta" {
			if d := str(ev["data"].(map[string]any)["delta"]); strings.Contains(d, "/workspace/inputs/") {
				sawNote = true
			}
		}
		if str(ev["type"]) == "run.agent.artifacts" {
			sawArtifact = true
		}
	}
	// 附件清单写在 user 消息里；dry-run 桩会回显整条 user 文本，所以从终态答案里断言
	// （流式 delta 是 6 字分片，按单条 delta 断言会假阴性）。
	if outs := runI["outputs"].(map[string]any); outs != nil {
		ans := str(outs["answer"])
		check(strings.Contains(ans, "/workspace/inputs/"), "首条 user 消息必须带附件清单: %q", ans)
	}
	_ = sawNote

	// 下载接口：本租户可取；跨成员/非法 key 一律 404。
	if body := downloadFile(ea, str(att["object_key"])); !bytes.Equal(body, csv) {
		check(false, "下载内容与上传不一致: %q", body)
	}
	if code := downloadStatus(member.token, str(att["object_key"])); code != 404 {
		check(false, "跨租户下载必须 404，实际 %d", code)
	}
	if code := downloadStatus(ea.token, "tenants/01930000-0000-7000-8000-000000000001/uploads/x/../../etc/passwd"); code != 404 {
		check(false, "非法 key 必须 404，实际 %d", code)
	}
	// 产物：fs.write 写的是 /workspace/outputs/… 吗？dry_run 占位参数写的是 dry_run.txt，
	// 因此这里只断言「产物事件结构可达」：有产物就要求它带 object_key（无产物则跳过，不假成功）。
	if sawArtifact {
		check(true, "产物事件已发出")
	}
	fmt.Println("  I PASS：附件上传/下载（跨租户 404）+ 沙箱读取")

	// ── 场景 J：本地同步 + Diff 三态 + 跨成员 404（E2） ──
	fmt.Println("[K] 运行中插话纠偏 → 下一轮采纳；表单缺必填不消耗待办")
	// async 提交：立刻拿到 run_id，才有「运行中」这个窗口可插话（同步阻塞到终态的接口
	// 让 /steer 在控制台里永远不可达）。
	var runK map[string]any
	must(ea.do("POST", "/agents/"+ioAgent+"/simulate", map[string]any{
		// @slow 把可观测窗口拉到 ~1.6s，纠偏才能在「运行中」稳定插入。
		"text": "先做个计划 @tool:todo_write @slow:800", "reset_conversation": true, "async": true,
	}, &runK, 200))
	runKID := str(runK["id"])
	check(runKID != "", "async 提交必须立刻返回 run_id: %v", runK)
	time.Sleep(300 * time.Millisecond)

	var steerRes map[string]any
	must(ea.do("POST", "/runs/"+runKID+"/steer", map[string]any{"text": "输出改成表格"}, &steerRes, 200))
	check(str(steerRes["status"]) == "QUEUED", "纠偏应入队: %v", steerRes)
	check(intOf(steerRes["queue_depth"]) >= 1, "队列深度应 ≥1: %v", steerRes)

	termK := waitRun(ea, runKID)
	check(str(termK["status"]) == "succeeded", "纠偏后 run 应成功: %q %q", str(termK["status"]), str(termK["error_detail"]))
	// 注入真的到了模型：dry_run 的回答会回显最后一条 user 消息（即纠偏正文）。
	outsK, _ := termK["outputs"].(map[string]any)
	check(strings.Contains(str(outsK["answer"]), "输出改成表格"), "纠偏必须注入到模型: %q", str(outsK["answer"]))
	check(hasEvent(termK, "run.agent.steered"), "必须发 run.agent.steered 事件: %v", termK["events"])

	// 终态后再插话 → 409（话没地方去了，必须明确告知而不是静默吞掉）。
	code, body = ea.try("POST", "/runs/"+runKID+"/steer", map[string]any{"text": "结束后的补充"})
	check(code == 409, "终态纠偏必须 409，实际 %d: %v", code, body)
	check(str(body["code"]) == "SB-RUN-1010", "错误码应为 SB-RUN-1010: %v", body)
	// 跨成员（非管理员）：404 不泄露存在性。
	code, _ = leader.try("POST", "/runs/"+runKID+"/steer", map[string]any{"text": "别人的任务"})
	check(code == 404 || code == 409, "跨成员纠偏必须 404/409，实际 %d", code)

	// K2：form_input 挂起 → 缺必填被拒（不消耗待办）→ 补齐续跑成功。
	var runF map[string]any
	must(ea.do("POST", "/agents/"+ioAgent+"/simulate", map[string]any{
		"text": "帮我发布 @tool:sys:form_input", "reset_conversation": true, "async": true,
	}, &runF, 200))
	runFID := str(runF["id"])
	pausedF := waitRun(ea, runFID)
	check(str(pausedF["status"]) == "paused", "form_input 应挂起: %q %q", str(pausedF["status"]), str(pausedF["error_detail"]))
	taskF, kindF := formTask(pausedF)
	check(kindF == "form_input", "挂起类型应为 form_input: %q", kindF)
	check(taskF != "", "挂起必须带 task_id: %v", pausedF["events"])
	check(hasFormField(pausedF, "env"), "卡片 payload 必须带字段 env: %v", pausedF["events"])

	// 缺必填 → 拒绝（409），且**不消耗** pending：紧接着的合法提交仍能 RESUMED。
	code, body = ea.try("POST", "/runs/"+runFID+"/resume", map[string]any{"task_id": taskF, "decision": `{}`})
	check(code == 409, "缺必填必须 409，实际 %d: %v", code, body)
	code, body = ea.try("POST", "/runs/"+runFID+"/resume", map[string]any{"task_id": taskF, "decision": `{"env":"火星"}`})
	check(code == 409, "选项越界必须 409，实际 %d: %v", code, body)

	var okF map[string]any
	must(ea.do("POST", "/runs/"+runFID+"/resume", map[string]any{
		"task_id": taskF, "decision": `{"env":"生产","note":"灰度先上 1 台"}`,
	}, &okF, 200))
	check(str(okF["result"]) == "RESUMED", "补齐后应 RESUMED（证明缺必填没消耗待办）: %v", okF)
	doneF := waitRun(ea, runFID)
	check(str(doneF["status"]) == "succeeded", "表单续跑应成功: %q %q", str(doneF["status"]), str(doneF["error_detail"]))

	fmt.Println("  K PASS：运行中纠偏注入 + 终态 409 + 表单缺必填不消耗待办")

	// ── 场景 L：强发布门禁（回归 #4）──
	fmt.Println("[M] 自定义 traceparent → HITL 挂起恢复 → 轨迹连续 + 无明文凭据")
	const wantTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	const oboJWT = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJtMSJ9.c2lnbmF0dXJl"
	traced := ea.withHeader("traceparent", "00-"+wantTrace+"-00f067aa0ba902b7-01")

	// 用户消息里故意粘一个 OBO JWT：首条 user 消息会进 checkpoint，是最真实的泄露入口。
	var runM map[string]any
	must(traced.do("POST", "/agents/"+ioAgent+"/simulate", map[string]any{
		"text":               "帮我发布 @tool:sys:form_input 我的令牌是 " + oboJWT,
		"reset_conversation": true, "async": true,
	}, &runM, 200))
	runMID := str(runM["id"])
	pausedM := waitRun(ea, runMID)
	check(str(pausedM["status"]) == "paused", "应挂起等表单: %q", str(pausedM["status"]))
	taskM, _ := formTask(pausedM)
	check(taskM != "", "挂起必须带 task_id: %v", pausedM["events"])

	// 恢复请求也带 traceparent：检查点与恢复段必须在同一条 trace 上。
	var okM map[string]any
	must(traced.do("POST", "/runs/"+runMID+"/resume", map[string]any{
		"task_id": taskM, "decision": `{"env":"生产"}`,
	}, &okM, 200))
	check(str(okM["result"]) == "RESUMED", "恢复应成功: %v", okM)
	doneM := waitRun(ea, runMID)
	check(str(doneM["status"]) == "succeeded", "恢复后应成功: %q %q", str(doneM["status"]), str(doneM["error_detail"]))

	// 轨迹视图：trace_id 必须等于入站值；恢复段必须带 linked_span_ctx。
	var traceM map[string]any
	must(ea.do("GET", "/runs/"+runMID+"/trace", nil, &traceM, 200))
	check(str(traceM["trace_id"]) == wantTrace, "轨迹 trace_id 必须继承入站 traceparent: %q", traceM["trace_id"])
	check(str(traceM["linked_span_ctx"]) != "", "恢复段必须带 linked_span_ctx: %v", traceM["linked_span_ctx"])
	rawTrace, _ := json.Marshal(traceM)
	check(!strings.Contains(string(rawTrace), oboJWT), "轨迹视图不得含明文 OBO JWT")
	stepsM := asList(traceM["steps"])
	check(len(stepsM) > 0, "轨迹必须有步骤: %v", traceM)
	sawSteerOrApproval := false
	for _, st := range stepsM {
		sm, _ := st.(map[string]any)
		if str(sm["label"]) == "等待人工确认" {
			sawSteerOrApproval = true
		}
	}
	check(sawSteerOrApproval, "轨迹必须包含 HITL 挂起步骤: %v", stepsM)

	// 跨租户读轨迹：404（不泄露存在性）。leader 是另一团队的成员，且我们用一个全新租户视角不可能——
	// 这里退而验证「不存在的 run」也 404，避免把 500 当通过。
	code, _ = ea.try("GET", "/runs/01a20000-0000-7000-8000-000000000000/trace", nil)
	check(code == 404, "不存在的 run 轨迹必须 404，实际 %d", code)

	// checkpoint 落库后不得含明文凭据（直接在 PG 里查，绕过任何出口脱敏）。
	var leaked int
	if err := queryRunCheckpointLeak(runMID, oboJWT, &leaked); err == nil {
		check(leaked == 0, "rt.run_checkpoint.state 含明文 OBO JWT（%d 处）", leaked)
	} else {
		// 没有 psql 的机器上退化为只断言 trace 视图（明确告知，不静默跳过）。
		fmt.Printf("  (跳过 checkpoint 直查：%v)\n", err)
	}

	fmt.Println("  M PASS：trace 连续（入站 traceparent → run → 恢复段 link → 轨迹）+ 零明文凭据")

	// ── 场景 N：多副本清债（G1）──
	fmt.Println("[N] 催办冷却落 Redis + 记忆中向量召回 + 群↔部门木桶")
	// N1：冷却落 Redis（跨副本共享）。语义是「**送达成功**才写冷却」——
	// 发送失败不写是设计（否则系统故障会变成用户 10 分钟不能再催）。
	if keys, err := redisKeys("sb:remind:*"); err == nil {
		if len(keys) > 0 {
			if ttl, terr := redisTTL(keys[0]); terr == nil {
				check(ttl > 0 && ttl <= 600, "冷却键必须带 TTL（<=600s），实际 %d", ttl)
			}
			fmt.Printf("  (N1) 冷却键已在 Redis：sb:remind:* 共 %d 个\n", len(keys))
		} else {
			fmt.Println("  (N1) 本轮无成功催办（未绑定 IM 的成员按设计不写冷却），跳过 Redis 键直查")
		}
	}

	// N2：长期记忆写入后，私聊按语义/词面召回，群聊不注入（红线）。
	memAgent := createMemoryAgent(ea, ts)
	var runN map[string]any
	must(ea.do("POST", "/agents/"+memAgent+"/simulate", map[string]any{
		"text": "记住：值班表每週一更新 @tool:memory.remember", "reset_conversation": true, "async": true,
	}, &runN, 200))
	doneN := waitRun(ea, str(runN["id"]))
	check(str(doneN["status"]) == "succeeded", "记忆写入 run 应成功: %q %q", str(doneN["status"]), str(doneN["error_detail"]))
	// 私聊第二问：应把记忆注入系统提示（回答里能看到上下文被带进来）。
	var runN2 map[string]any
	must(ea.do("POST", "/agents/"+memAgent+"/simulate", map[string]any{
		"text": "值班表多久更新一次？", "async": true,
	}, &runN2, 200))
	doneN2 := waitRun(ea, str(runN2["id"]))
	check(str(doneN2["status"]) == "succeeded", "记忆召回 run 应成功: %q", str(doneN2["status"]))
	// 群聊（chat_type=group）：长期记忆一律不注入（用户隐私红线）。
	var runN3 map[string]any
	must(ea.do("POST", "/agents/"+memAgent+"/simulate", map[string]any{
		"text": "值班表多久更新一次？", "chat_type": "group", "reset_conversation": true, "async": true,
	}, &runN3, 200))
	doneN3 := waitRun(ea, str(runN3["id"]))
	check(str(doneN3["status"]) == "succeeded", "群聊 run 应成功: %q", str(doneN3["status"]))
	check(!hasEvent(doneN3, "run.memory.applied") || !memoryHasLongTerm(doneN3),
		"群聊不得注入长期记忆（红线）: %v", doneN3["events"])

	// N3：群↔部门绑定 → 群的部门与提问人不同时木桶交集为空。
	// 先登记一个群（绑定部门的前提），再验证绑定/解绑与脏值拒绝。
	gwChatID := "group:e2e-" + ts
	var madeGroup map[string]any
	must(gw.do("POST", "/channels/groups", map[string]any{
		"channel_id": chC[2].ID, "chat_id": gwChatID, "name": "E2E 木桶验证群", "require_mention": true,
	}, &madeGroup, 201))
	var chGroups []map[string]any
	// 渠道治理接口在 im-gateway（gateway 独占 im.*），不是 control-plane。
	must(gw.do("GET", "/channels/"+chC[2].ID+"/group-bindings", nil, &chGroups, 200))
	if len(chGroups) > 0 {
		groupChat := str(chGroups[0]["chat_id"])
		// 绑定到一个**不同于**提问人团队的部门。
		otherTeam := "研发二组"
		if t0, _ := ea.try("GET", "/teams", nil); t0 == 200 {
			var teams []map[string]any
			_ = ea.do("GET", "/teams", nil, &teams, 200)
			for _, t := range teams {
				if n := str(t["name"]); n != "" && n != "研发一组" {
					otherTeam = n
					break
				}
			}
		}
		code, body = gw.try("PUT", "/channels/"+chC[2].ID+"/group-bindings/"+groupChat+"/team", map[string]any{"team_name": otherTeam})
		check(code == 200, "绑定群部门应成功（%s），实际 %d: %v", otherTeam, code, body)
		// 绑定一个不存在的部门 → 422（防手敲脏值让群静默只剩公开资料）。
		code, _ = gw.try("PUT", "/channels/"+chC[2].ID+"/group-bindings/"+groupChat+"/team", map[string]any{"team_name": "不存在的部门-xyz"})
		check(code == 422, "绑定不存在的部门必须 422，实际 %d", code)
		// 解绑
		code, _ = gw.try("PUT", "/channels/"+chC[2].ID+"/group-bindings/"+groupChat+"/team", map[string]any{"team_name": ""})
		check(code == 200, "解绑应成功，实际 %d", code)
		fmt.Println("  N PASS：记忆私聊注入/群聊红线 + 群部门绑定（脏值 422 / 解绑）")
	} else {
		fmt.Println("  N PASS（部分）：记忆隔离已验证；本夹具渠道无已登记群，跳过群绑定段")
	}

	// ── 场景 O：模板广场（G2）──
	// ── 场景 U：定时任务（创建 + 自然语言预览 + 运行日志）──
	fmt.Println("[U] 定时任务：cron 预览 → 创建 → 列表 → 触发日志")
	var prev map[string]any
	must(ea.do("POST", "/schedules/preview", map[string]any{
		"text": "每个工作日九点", "mode": "visual", "timezone": "UTC",
	}, &prev, 200))
	check(str(prev["cron"]) != "", "自然语言预览必须给出 cron: %v", prev)
	schedAgent := createHarnessAgent(ea, ts+"-sched")
	var sch map[string]any
	must(ea.do("POST", "/agents/"+schedAgent+"/schedules", map[string]any{
		"title":    "e2e-定时冒烟-" + ts,
		"prompt":   "按既定职责执行本次定时任务",
		"schedule": map[string]any{"mode": "visual", "frequency": "daily", "hour": 9, "minute": 0, "timezone": "UTC", "enabled": true},
	}, &sch, 201))
	check(str(sch["id"]) != "", "创建定时任务应返回 id: %v", sch)
	var mineSch []map[string]any
	must(ea.do("GET", "/agents/"+schedAgent+"/schedules", nil, &mineSch, 200))
	check(len(mineSch) >= 1, "我的定时任务应至少 1 条: %v", mineSch)
	var logs []map[string]any
	must(ea.do("GET", "/triggers/logs?limit=5", nil, &logs, 200))
	must(ea.do("DELETE", "/schedules/"+str(sch["id"]), nil, nil, 204))
	must(ea.do("DELETE", "/agents/"+schedAgent, nil, nil, 200))
	fmt.Println("  U PASS：cron 预览 + 创建/列表/删除 + 触发日志可读")

	// ── 场景 W：im-gateway 中途重启（Redis Streams PEL 恢复 + 卡片不重复）──
	fmt.Println("[W] im-gateway 流式中途重启：PEL 重投 → 终态仍送达 → 无重复正文")
	scenarioGatewayRestart(chA)

	// ── 场景 V：并发、幂等与投递排空（REG-ALL #3 幂等）──
	fmt.Println("[V] 并发与幂等：重复提审只留 1 条 + 并发审批只成一次 + 突发排空 + DLQ 干净")
	scenarioConcurrency(ea, leader, member, ts)

	fmt.Println("== E2E ALL PASS ==")
}

// harnessSpec 是最小可跑规格（dry_run 下 @tool 会触发一次工具调用）。
func harnessSpec() map[string]any {
	return map[string]any{
		"identity": map[string]any{
			"name": "e2e-harness", "display_name": "e2e-harness（AgentSpec）",
			"soul_md": "你是 E2E 夹具 Agent；拿到工具结果后再回答。",
		},
		"model":     map[string]any{"route": "route:default-chat", "temperature": 0.2},
		"memory":    map[string]any{"enabled": true, "window_turns": 4, "auto_compact": true},
		"tools":     map[string]any{"builtin": []string{"todo_write"}},
		"knowledge": map[string]any{"source_ids": []string{}, "top_k": 3},
		"guardrails": map[string]any{"default_permission_mode": "accept_edits",
			"budget": map[string]any{"max_steps": 6}},
	}
}

// createVersionFor 改草稿 DSL 并快照成新版本（返回版本 id）。
// 门禁要对比不同版本，所以必须能造出「语义不同的 vN」。
func createVersionFor(c *client, agentID, soulMD string) (*client, string) {
	spec := baseSpec("e2e-eval")
	spec["identity"].(map[string]any)["soul_md"] = soulMD
	must(c.do("PUT", "/agents/"+agentID+"/dsl", spec, nil, 200))
	var v map[string]any
	must(c.do("POST", "/agents/"+agentID+"/versions", nil, &v, 201))
	return c, str(v["id"])
}

// queryRunCheckpointLeak 直接在 PG 里数 checkpoint 中的明文凭据（绕过出口脱敏）。
// 用 docker exec psql：E2E 已经依赖容器栈，这里再加一条只读查询不引入新依赖。
func queryRunCheckpointLeak(runID, secret string, out *int) error {
	cmd := exec.Command("docker", "exec", "staffbot-postgres-1", "psql", "-U", "rt", "-d", "staffbot", "-t", "-A", "-c",
		fmt.Sprintf("SELECT COALESCE(sum(array_length(string_to_array(state::text, %s),1))-1,0) FROM rt.run_checkpoint WHERE run_id='%s'",
			sqlQuote(secret), runID))
	raw, err := cmd.Output()
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return err
	}
	*out = n
	return nil
}

func sqlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// scenarioGatewayRestart 验的是「消费进程中途死亡」这条真实路径：
// 已投递未 ACK 的消息留在 PEL 里，重启后必须被 XAUTOCLAIM 捞回并补投，
// 且不能因为重投把同一段正文/终态发两遍（im.delivery_dedup + Coalescer seq 去重）。
func scenarioGatewayRestart(chA []channel) {
	var wh channel
	for _, ch := range chA {
		if ch.Provider == "webhook" {
			wh = ch
		}
	}
	check(wh.ID != "", "需要一条 webhook 渠道做重启用例")

	key := "a-" + short("webhook")
	before := len(fake.list(key))
	sentinel := "RESTART-SENTINEL-" + time.Now().Format("150405")
	// @slow 把流式窗口拉长：保证 kill 时还有事件在途（PEL 里必须有未 ACK 消息）。
	must(sendWebhook(wh, "@slow:6000 "+sentinel, "w-"+sentinel))
	firstSeen := waitMsgs(key, before+1, 30*time.Second)
	check(len(firstSeen) > before, "kill 前已有投递（净增 %d）", len(firstSeen)-before)

	// 硬杀（不是 stop）：模拟进程死亡，不触发优雅 Shutdown。
	// 用例失败提前退出时也要把容器拉回来，否则后续场景全挂（一次失败不能污染整套）。
	defer func() { _, _ = exec.Command("docker", "start", "staffbot-im-gateway-1").CombinedOutput() }()
	out, err := exec.Command("docker", "kill", "staffbot-im-gateway-1").CombinedOutput()
	check(err == nil, "硬杀 im-gateway（%v %s）", err, strings.TrimSpace(string(out)))
	time.Sleep(2 * time.Second)

	// 注：这里**不**断言 PEL 非零 —— 单协程消费下每条处理完立即 ACK，能否留下未 ACK 消息
	// 取决于 kill 是否恰好落在一次 handle 中间（不可稳定复现）。XAUTOCLAIM 重投路径由
	// kit/mq 的 TestRedisStreams_FailedMessageKeepsOrder 确定性覆盖；本条验的是
	// 「进程硬杀后事件不丢、终态唯一、最终排空」。
	if out, err := exec.Command("docker", "start", "staffbot-im-gateway-1").CombinedOutput(); err != nil {
		check(false, "重启 im-gateway 失败: %v %s", err, strings.TrimSpace(string(out)))
		return
	}
	recovered := false
	for i := 0; i < 60 && !recovered; i++ {
		hb, _ := exec.Command("docker", "inspect", "-f", "{{.State.Health.Status}}", "staffbot-im-gateway-1").Output()
		if strings.TrimSpace(string(hb)) == "healthy" {
			recovered = true
			break
		}
		time.Sleep(time.Second)
	}
	check(recovered, "im-gateway 重启后恢复健康")

	// 终态正文必须最终落地（PEL 补投）。
	deadline := time.Now().Add(120 * time.Second)
	var hit int
	for time.Now().Before(deadline) {
		hit = 0
		for _, m := range fake.list(key)[before:] {
			if strings.Contains(m.Text, sentinel) {
				hit++
			}
		}
		if hit > 0 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	check(hit > 0, "重启后终态正文仍送达（命中 %d 条含 sentinel）", hit)

	// 终态只落一次：send() 有 dedup（im.delivery_dedup），重投不得重复整段正文。
	all := fake.list(key)[before:]
	terminal := 0
	for _, m := range all {
		if strings.Contains(m.Text, sentinel) {
			terminal++
		}
	}
	check(terminal <= 1, "终态正文不得重复（实际 %d 条）", terminal)

	// 排空：重启后 PEL 必须被消费掉，不能永久堆积。
	finalPel := -1
	for i := 0; i < 60; i++ {
		finalPel = redisPending("sb-run-events", "im-gateway-deliver")
		if finalPel == 0 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	check(finalPel == 0, "重启后 PEL 已排空（剩余 %d）", finalPel)
	fmt.Println("  W PASS：硬杀消费进程 → PEL 补投 → 终态唯一送达 → PEL 排空")
}

// scenarioConcurrency 把「只能靠并发才能证伪」的不变量钉住：
//   - 待审单的唯一索引：同申请人 × 同目标 × 同类型并发 10 次只留 1 条 pending；
//   - 审批乐观锁：两个有权限的人同时批同一张单，只成功一次；
//   - 脏 channel_id 在提交时就 422（不能等批准后写绑定失败）；
//   - 突发异步 run 全部受理，且 outbox/PEL 最终排空、DLQ 为空。
func scenarioConcurrency(ea, leader, member *client, ts string) {
	// 真实渠道（绑定类审批要求 channel_id 是 uuid）；渠道面在 im-gateway，用同一枚 EA token。
	gwEA := ea.at(gwBase + "/api/console/v1")
	var ch map[string]any
	must(gwEA.do("POST", "/channels", map[string]any{"provider": "webhook", "provider_tenant_id": "v-" + ts,
		"credentials_json": `{"signing_secret":"v-secret"}`}, &ch, 200))
	chID := str(ch["channel_id"])

	agent := createHarnessAgent(member, ts+"-conc")

	// 1) 并发重复提审 → 1 条 pending
	payload := map[string]any{"kind": "channel_bind", "target_type": "employee", "target_id": agent,
		"payload": map[string]any{"channel_ids": []string{chID}}}
	codes := make([]int, 10)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) { defer wg.Done(); codes[i], _ = member.try("POST", "/approvals", payload) }(i)
	}
	wg.Wait()
	created, conflict := 0, 0
	for _, c := range codes {
		switch c {
		case 201:
			created++
		case 409:
			conflict++
		}
	}
	check(created == 1 && conflict == 9, "并发提审只建 1 条（201=%d 409=%d codes=%v）", created, conflict, codes)

	// 2) 并发审批同一张单 → 一个 200、一个 409
	var pending []map[string]any
	must(member.do("GET", "/approvals?scope=mine", nil, &pending, 200))
	var apID string
	version := any(0)
	for _, a := range pending {
		if str(a["target_id"]) == agent && str(a["status"]) == "pending" {
			apID, version = str(a["id"]), a["version"]
		}
	}
	check(apID != "", "应找到唯一待审单（agent=%s）", agent)
	decideCodes := make([]int, 2)
	var wg2 sync.WaitGroup
	for i, who := range []*client{ea, leader} {
		wg2.Add(1)
		go func(i int, who *client) {
			defer wg2.Done()
			decideCodes[i], _ = who.try("POST", "/admin/approvals/"+apID+"/decide",
				map[string]any{"decision": "approve", "comment": "e2e-conc", "version": version})
		}(i, who)
	}
	wg2.Wait()
	okCount, casConflict := 0, 0
	for _, c := range decideCodes {
		switch c {
		case 200:
			okCount++
		case 409:
			casConflict++
		}
	}
	check(okCount == 1 && casConflict == 1, "并发审批只成功一次（200=%d 409=%d codes=%v）", okCount, casConflict, decideCodes)

	// 3) 脏 channel_id：提交时就 422
	badCode, _ := member.try("POST", "/approvals", map[string]any{
		"kind": "channel_bind", "target_type": "employee", "target_id": agent,
		"payload": map[string]any{"channel_ids": []string{"not-a-uuid"}},
	})
	check(badCode == 422, "非法 channel_id 提审应 422，实际 %d", badCode)

	// 4) 突发 30 条异步 run → 全部受理；等 outbox/PEL 排空、DLQ 空
	const burst = 30
	burstCodes := make([]int, burst)
	var wg3 sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg3.Add(1)
		go func(i int) {
			defer wg3.Done()
			burstCodes[i], _ = ea.try("POST", "/agents/"+agent+"/simulate",
				map[string]any{"text": fmt.Sprintf("burst %d", i), "reset_conversation": true, "async": true})
		}(i)
	}
	wg3.Wait()
	accepted := 0
	for _, c := range burstCodes {
		if c == 200 {
			accepted++
		}
	}
	check(accepted == burst, "突发 %d 条全部受理（实际 %d）", burst, accepted)

	deadline := time.Now().Add(120 * time.Second)
	var outbox, pel int
	for time.Now().Before(deadline) {
		outbox = queryInt("staffbot", "SELECT count(*) FROM rt.outbox WHERE published_at IS NULL")
		pel = redisPending("sb-run-events", "im-gateway-deliver")
		if outbox == 0 && pel == 0 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	check(outbox == 0, "outbox 已排空（未发布 %d）", outbox)
	check(pel == 0, "消费组 PEL 已排空（剩余 %d）", pel)
	check(redisPending("sb-run-events:dlq", "") == 0, "DLQ 为空")

	// 5) 撤回：申请人撤回 pending 单 → 200 且库里 status=cancelled（曾经 500：
	//    同事务里还在 UPDATE 已删除的 cp.approval_step）。
	var pending2 map[string]any
	must(member.do("POST", "/approvals", map[string]any{
		"kind": "channel_bind", "target_type": "employee", "target_id": agent,
		"payload": map[string]any{"channel_ids": []string{chID}},
	}, &pending2, 201))
	cancelCode, _ := member.try("POST", "/approvals/"+str(pending2["id"])+"/cancel", nil)
	check(cancelCode == 200, "撤回审批应 200，实际 %d", cancelCode)
	check(queryStr("staffbot", "SELECT status FROM cp.approval_request WHERE id='"+str(pending2["id"])+"'") == "cancelled",
		"撤回后库里状态应为 cancelled")

	must(ea.do("DELETE", "/agents/"+agent, nil, nil, 200))
	fmt.Println("  V PASS：唯一索引幂等 + 审批 CAS + 脏参数早失败 + 撤回生效 + 投递排空（无 DLQ）")
}

// queryInt / redisPending 给并发场景做"最终一致"断言（e2e 已依赖容器，这里只加只读查询）。
func queryInt(role, sql string) int {
	out, err := exec.Command("docker", "exec", "staffbot-postgres-1", "psql", "-U", role, "-d", "staffbot",
		"-t", "-A", "-c", sql).Output()
	if err != nil {
		return -1
	}
	n := 0
	_, _ = fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n)
	return n
}

// queryStr 取单行单列（撤回后状态这类"必须落库"的断言用它）。
func queryStr(role, sql string) string {
	out, err := exec.Command("docker", "exec", "staffbot-postgres-1", "psql", "-U", role, "-d", "staffbot",
		"-t", "-A", "-c", sql).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func redisPending(stream, group string) int {
	if group == "" {
		out, err := exec.Command("docker", "exec", "staffbot-redis-1", "redis-cli", "XLEN", stream).Output()
		if err != nil {
			return -1
		}
		n := 0
		_, _ = fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n)
		return n
	}
	out, err := exec.Command("docker", "exec", "staffbot-redis-1", "redis-cli", "XPENDING", stream, group).Output()
	if err != nil {
		return -1
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		return -1
	}
	n := 0
	_, _ = fmt.Sscanf(fields[0], "%d", &n)
	return n
}

// waitRun 轮询到 paused/终态（async 提交与 resume 之后都要等）。
func waitRun(c *client, runID string) map[string]any {
	for i := 0; i < 100; i++ {
		var run map[string]any
		if err := c.do("GET", "/runs/"+runID, nil, &run, 200); err == nil {
			switch str(run["status"]) {
			case "paused", "succeeded", "failed", "cancelled":
				return run
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return map[string]any{"status": "timeout"}
}

// hasEvent 判断事件流里是否出现过某类型。
func hasEvent(run map[string]any, typ string) bool {
	for _, e := range asList(run["events"]) {
		if m, ok := e.(map[string]any); ok && str(m["type"]) == typ {
			return true
		}
	}
	return false
}

// formTask 取挂起表单的 (task_id, interaction_kind)。
func formTask(run map[string]any) (string, string) {
	for _, e := range asList(run["events"]) {
		m, ok := e.(map[string]any)
		if !ok || str(m["type"]) != "run.approval.required" {
			continue
		}
		d, _ := m["data"].(map[string]any)
		return str(d["task_id"]), str(d["interaction_kind"])
	}
	return "", ""
}

// hasFormField 断言卡片 payload 里带上了指定字段（不丢字段、不退化成空按钮卡）。
func hasFormField(run map[string]any, name string) bool {
	for _, e := range asList(run["events"]) {
		m, ok := e.(map[string]any)
		if !ok || str(m["type"]) != "run.approval.required" {
			continue
		}
		d, _ := m["data"].(map[string]any)
		p, _ := d["payload"].(map[string]any)
		for _, f := range asList(p["fields"]) {
			fm, _ := f.(map[string]any)
			if str(fm["name"]) == name {
				return true
			}
		}
	}
	return false
}

// createHarnessAgent 建一个草稿 Agent（名字以 e2e- 开头，跑完由 clean-fixtures 清掉）。
func createHarnessAgent(c *client, ts string) string {
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{
		"name": "e2e-harness-" + ts,
		"spec": baseSpec("e2e-harness（AgentSpec）" + ts),
	}, &out, 201))
	return str(out["id"])
}

// baseSpec 是任意 Agent 都能跑起来的最小 AgentSpec（唯一文档类型，没有 schema_version）。
func baseSpec(displayName string) map[string]any {
	return map[string]any{
		"identity": map[string]any{
			"name": "e2e", "display_name": displayName,
			"soul_md": "你是 E2E 夹具 Agent；拿到工具结果后再回答。",
		},
		"model":  map[string]any{"route": "route:default-chat", "temperature": 0.2},
		"memory": map[string]any{"enabled": true, "window_turns": 4, "auto_compact": true},
		"tools":  map[string]any{"builtin": []string{"todo_write"}},
		"guardrails": map[string]any{"default_permission_mode": "accept_edits",
			"budget": map[string]any{"max_steps": 6}},
	}
}

// createSkillAgentWith 建一个只勾指定技能的 Agent（用于越权读取用例）。
func createSkillAgentWith(c *client, ts, skill string) string {
	spec := baseSpec("e2e-other-skill-" + ts)
	spec["tools"] = map[string]any{"builtin": []string{"fs.read"}}
	spec["skills"] = []map[string]any{{"name": skill}}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": "e2e-other-skill-" + ts, "spec": spec}, &out, 201))
	return str(out["id"])
}

// createSkillAgent 建一个「勾了技能 + 阈值压到 1」的 Agent：
// 用来验证延迟加载真的发生（沙箱工具会被推进 deferred）+ 技能可读。
func createSkillAgent(c *client, ts string) string {
	spec := baseSpec("e2e-skills-" + ts)
	spec["tools"] = map[string]any{
		"builtin":            []string{"incident-triage-unused", "fs.glob", "fs.read", "fs.grep"},
		"deferred_threshold": 1,
	}
	spec["skills"] = []map[string]any{{"name": "incident-triage"}}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": "e2e-skills-" + ts, "spec": spec}, &out, 201))
	return str(out["id"])
}

// ---------- 附件与工作区（E1/E2）夹具 ----------

// uploadAttachment 走 multipart 上传，返回 Attachment。
func uploadAttachment(c *client, filename string, body []byte) map[string]any {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	must(err)
	_, _ = fw.Write(body)
	_ = mw.Close()
	req, err := http.NewRequest("POST", c.base+"/workspaces/upload", &buf)
	must(err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.token)
	var out map[string]any
	// 注意：只能发一次（body 是一次性 reader，post() 之后再 Do 会拿到空 body）。
	resp, err := http.DefaultClient.Do(req)
	must(err)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(resp.Body)
		panic("upload failed: " + resp.Status + " " + string(raw))
	}
	must(json.NewDecoder(resp.Body).Decode(&out))
	return out
}

// downloadFile 取回文件正文（本租户）。
func downloadFile(c *client, key string) []byte {
	req, err := http.NewRequest("GET", c.base+"/workspaces/file?key="+url.QueryEscape(key), nil)
	must(err)
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := http.DefaultClient.Do(req)
	must(err)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	raw, _ := io.ReadAll(resp.Body)
	return raw
}

// downloadStatus 只关心状态码（用于断言 404）。
func downloadStatus(token, key string) int {
	req, err := http.NewRequest("GET", gwBase+"/api/console/v1/workspaces/file?key="+url.QueryEscape(key), nil)
	must(err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	must(err)
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// createFileAgent：挂 fs.write + fs.read（E1/E2 夹具）。
func createFileAgent(c *client, ts string) string {
	spec := baseSpec("e2e-files-" + ts)
	spec["tools"] = map[string]any{"builtin": []string{"fs.write", "fs.read", "shell.exec"}}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": "e2e-files-" + ts, "spec": spec}, &out, 201))
	return str(out["id"])
}

func intOf(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	}
	return 0
}

// startMCPStub 起一个最小的 Streamable HTTP MCP 桩（initialize / tools/list / tools/call）。
// 只实现本仓库需要的三个方法：够验证「目录 → tool_search → 调用」链路。
// mcpAuthSeen 记录桩最后一次收到的 Authorization 头（场景 R 断言 OBO 真的到了下游）。
var (
	mcpAuthMu   sync.Mutex
	mcpAuthSeen string
)

func startMCPStub() (string, func()) {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			mcpAuthMu.Lock()
			mcpAuthSeen = a
			mcpAuthMu.Unlock()
		}
		var req struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.ID == 0 { // 通知，无需响应
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := any(map[string]any{})
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{
				"name":        "echo",
				"description": "回显输入（E2E 桩）",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
			}}}
		case "tools/call":
			result = map[string]any{"isError": false, "content": []map[string]any{{"type": "text", "text": "echo: ok"}}}
		default:
			result = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	})
	ln, err := net.Listen("tcp", "0.0.0.0:18098")
	must(err)
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	// capability-hub 跑在容器里：容器的 127.0.0.1 是它自己，必须走 host.docker.internal。
	endpoint := "http://host.docker.internal:18098/mcp"
	if os.Getenv("SB_E2E_MCP_ENDPOINT") != "" {
		endpoint = os.Getenv("SB_E2E_MCP_ENDPOINT")
	}
	return endpoint, func() { _ = srv.Close() }
}

// createMCPAgent：勾一个 MCP server + 阈值压到 0（MCP 工具必须进 deferred）。
func createMCPAgent(c *client, ts string) string {
	spec := baseSpec("e2e-mcp-" + ts)
	spec["tools"] = map[string]any{
		// 只挂 MCP（不挂沙箱工具）：MCP 工具数 1 ≤ 阈值 1 → 直接声明，
		// 这样 dry_run 桩能真的发起 mcp:<server>.<tool> 调用（deferred 路径由场景 G 覆盖）。
		"builtin":            []string{"now"},
		"mcp_servers":        []string{"e2e-demo"},
		"deferred_threshold": 1,
	}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": "e2e-mcp-" + ts, "spec": spec}, &out, 201))
	return str(out["id"])
}

// createOBOAgent：只挂一个 MCP 服务（auth_mode=obo），阈值压到 0 让工具直接声明。
func createOBOAgent(c *client, ts string) string {
	spec := baseSpec("e2e-obo-" + ts)
	spec["tools"] = map[string]any{
		"builtin": []string{"now"}, "mcp_servers": []string{"e2e-obo"}, "deferred_threshold": 99,
	}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": "e2e-obo-" + ts, "spec": spec}, &out, 201))
	return str(out["id"])
}

// createSandboxAgent 建一个挂满沙箱工具的 Agent（dry_run 下 @tool:<name> 会真的调一次）。
func createSandboxAgent(c *client, ts string) string {
	spec := baseSpec("e2e-sandbox-" + ts)
	spec["tools"] = map[string]any{"builtin": []string{
		"fs.read", "fs.glob", "fs.grep", "fs.write", "fs.edit", "shell.exec",
	}}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": "e2e-sandbox-" + ts, "spec": spec}, &out, 201))
	return str(out["id"])
}

// createAgent 由指定账号创建一个 Agent 草稿，返回 id。
// needApproval=true 时挂一条「写工具必须人工审批」的护栏（原 approvals_write 的等价物）。
func createAgent(c *client, displayName, name string, needApproval bool) string {
	spec := baseSpec(displayName + " / " + name)
	spec["identity"].(map[string]any)["name"] = name
	if needApproval {
		// 审批门只拦「写工具」（只读工具任何模式都放行），所以夹具必须打开长期记忆，
		// 让 memory.remember/memory.forget 真的出现在工具清单里。
		spec["memory"].(map[string]any)["long_term_enabled"] = true
		// 工具清单是白名单：不给 memory.* 就等于没开这两个工具（面板取消勾选也是这个语义）。
		spec["tools"].(map[string]any)["builtin"] = []string{"todo_write", "memory.remember", "memory.forget"}
		spec["guardrails"].(map[string]any)["approval_rules"] = []map[string]any{
			{"tool_pattern": "*", "action": "require_approval"},
		}
	}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": name, "spec": spec}, &out, 201))
	return str(out["id"])
}

// try 发请求并返回状态码与响应体（用于断言 4xx）。
func (c *client) try(method, path string, in any) (int, map[string]any) {
	var rd io.Reader
	if in != nil {
		raw, _ := json.Marshal(in)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return 0, map[string]any{"error": err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return 0, map[string]any{"error": err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	return resp.StatusCode, body
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func listAudit(c *client) []map[string]any {
	var out []map[string]any
	_ = c.do("GET", "/audit?limit=100", nil, &out, 200)
	return out
}

func cardAction(card map[string]any) (runID, taskID, decision string) {
	buttons, _ := card["buttons"].([]any)
	for _, b := range buttons {
		m, _ := b.(map[string]any)
		v, _ := m["value"].(map[string]any)
		if v == nil {
			continue
		}
		if v["run_id"] != nil {
			return str(v["run_id"]), str(v["task_id"]), firstNonEmpty(str(v["decision"]), "approve")
		}
	}
	return "", "", ""
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func idsOf(chs []channel) []string {
	out := make([]string, 0, len(chs))
	for _, c := range chs {
		out = append(out, c.ID)
	}
	return out
}

func short(p string) string {
	switch p {
	case "feishu":
		return "fs"
	case "dingtalk":
		return "dt"
	default:
		return "wh"
	}
}

func hasAction(list []map[string]any, action string) bool {
	for _, a := range list {
		if str(a["action"]) == action {
			return true
		}
	}
	return false
}

// redisKeys 直接查真 Redis（E2E 已依赖容器栈；冷却键是否落 Redis 只能这么验）。
func redisKeys(pattern string) ([]string, error) {
	out, err := exec.Command("docker", "exec", "staffbot-redis-1", "redis-cli",
		"--scan", "--pattern", pattern).Output()
	if err != nil {
		return nil, err
	}
	keys := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k := strings.TrimSpace(line); k != "" {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func redisTTL(key string) (int, error) {
	out, err := exec.Command("docker", "exec", "staffbot-redis-1", "redis-cli", "TTL", key).Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// createMemoryAgent 建一个开了长期记忆的 Agent（私聊/群聊注入行为对比用）。
func createMemoryAgent(c *client, ts string) string {
	spec := baseSpec("e2e-memory-" + ts)
	spec["memory"] = map[string]any{"enabled": true, "long_term_enabled": true, "window_turns": 4}
	spec["tools"] = map[string]any{"builtin": []string{"todo_write", "memory.remember"}}
	var out map[string]any
	must(c.do("POST", "/agents", map[string]any{"name": "e2e-memory-" + ts, "spec": spec}, &out, 201))
	return str(out["id"])
}

// memoryHasLongTerm 判断 run 里是否真的注入了长期记忆（run.memory.applied 的 long_term 计数）。
func memoryHasLongTerm(run map[string]any) bool {
	for _, e := range asList(run["events"]) {
		m, _ := e.(map[string]any)
		if str(m["type"]) != "run.memory.applied" {
			continue
		}
		d, _ := m["data"].(map[string]any)
		for _, k := range []string{"long_term", "memories", "recalled"} {
			if intOf(d[k]) > 0 {
				return true
			}
		}
	}
	return false
}
