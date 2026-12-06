package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"staffbot/kit/secret"
	"staffbot/services/im-gateway/adapter"
	"staffbot/services/im-gateway/domain"
	"staffbot/services/im-gateway/ports"
	"staffbot/services/im-gateway/stream"
)

type fakeStore struct {
	ports.Store
	mu       sync.Mutex
	ch       *domain.Channel
	dedup    map[string]bool
	sessions int
	refs     []domain.MessageRef
	// groupTeams 是 chat_id → 绑定部门（群聊木桶作用域）。
	groupTeams map[string]string
	routes     map[string]*domain.RunRoute
	delivered  map[string]bool
	bindings   map[string]*domain.Binding
	// MemberByIDFunc 覆盖「按成员反查 provider_user_id」的行为（定向私聊用）。
	MemberByIDFunc func(tenantID, channelID, memberID string) (*domain.Binding, error)
	lastDMID       string
}

func (f *fakeStore) SaveRunRoute(_ context.Context, r *domain.RunRoute) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routes == nil {
		f.routes = map[string]*domain.RunRoute{}
	}
	cp := *r
	f.routes[r.RunID] = &cp
	return nil
}

func (f *fakeStore) GetRunRoute(_ context.Context, runID string) (*domain.RunRoute, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.routes[runID], nil
}

func (f *fakeStore) MarkRunRestricted(_ context.Context, runID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.routes[runID]; ok {
		r.Restricted = true
	}
	return nil
}

func (f *fakeStore) IsDelivered(_ context.Context, runID string, seq int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.delivered[runID+":"+strconv.FormatInt(seq, 10)], nil
}

func (f *fakeStore) MarkDelivered(_ context.Context, runID string, seq int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := runID + ":" + strconv.FormatInt(seq, 10)
	if f.delivered == nil {
		f.delivered = map[string]bool{}
	}
	if f.delivered[k] {
		return false, nil
	}
	f.delivered[k] = true
	return true, nil
}

func (f *fakeStore) GetChannelByWebhookID(context.Context, string) (*domain.Channel, error) {
	return f.ch, nil
}

func (f *fakeStore) GetChannel(_ context.Context, id string) (*domain.Channel, error) {
	if f.ch == nil || f.ch.ID != id {
		return nil, domain.ErrNotFound
	}
	cp := *f.ch
	return &cp, nil
}

func (f *fakeStore) UpsertChannel(_ context.Context, ch *domain.Channel) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ch = ch
	return nil
}

func (f *fakeStore) MarkDedup(_ context.Context, _, eventID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dedup[eventID] {
		return false, nil
	}
	f.dedup[eventID] = true
	return true, nil
}

func (f *fakeStore) MemberByProvider(_ context.Context, _ string, providerUserID string) (*domain.Binding, error) {
	if f.bindings != nil {
		if b, ok := f.bindings[providerUserID]; ok {
			return b, nil
		}
	}
	return nil, nil
}

func (f *fakeStore) AnyBindingByMember(_ context.Context, _ string, memberID string) (*domain.Binding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.bindings[memberID]; ok {
		return b, nil
	}
	return nil, domain.ErrNotFound
}

func (f *fakeStore) MemberByID(ctx context.Context, tenantID, channelID, memberID string) (*domain.Binding, error) {
	if f.MemberByIDFunc == nil {
		return nil, domain.ErrNotFound
	}
	if b, err := f.MemberByIDFunc(tenantID, channelID, memberID); err == nil {
		f.mu.Lock()
		f.lastDMID = b.ProviderUserID
		f.mu.Unlock()
		return b, nil
	}
	return nil, domain.ErrNotFound
}

func (f *fakeStore) UpsertChatSession(context.Context, string, string, string, string, string) (string, error) {
	f.sessions++
	return "sess-1", nil
}

func (f *fakeStore) SaveMessageRef(_ context.Context, r domain.MessageRef) error {
	f.refs = append(f.refs, r)
	return nil
}

type fakeDir struct {
	mode string
}

func (fakeDir) ResolveByChannel(context.Context, string, string) (*ports.Snapshot, error) {
	return &ports.Snapshot{EmployeeID: "emp-1", VersionID: "v1", DSL: []byte(`{}`)}, nil
}

func (fakeDir) SteerRun(context.Context, string, string, string) (string, error) {
	return "QUEUED", nil
}

func (fakeDir) TeamNames(context.Context, string) ([]string, error) {
	return []string{"研发一组", "研发二组"}, nil
}

func (f fakeDir) GetUserMode(context.Context, string, string) (string, string, bool, error) {
	if f.mode == "" {
		return "default", "default", false, nil
	}
	return f.mode, "default", true, nil
}

func (f *fakeDir) SetUserMode(_ context.Context, _, _, mode string) (string, error) {
	if mode == "reset" { // 与 control-plane 同语义：删覆盖 → 回创建者默认
		f.mode = ""
		return "default", nil
	}
	f.mode = mode
	return mode, nil
}

type fakeRT struct {
	mu           sync.Mutex
	submits      int
	lastMode     string
	lastChatType string
	resumes      []string
}

func (f *fakeRT) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.submits
}

func (f *fakeRT) SubmitTurn(_ context.Context, in ports.TurnInput) (ports.RunOutput, error) {
	f.mu.Lock()
	f.lastMode = in.PermissionMode
	f.lastChatType = in.ChatType
	f.mu.Unlock()
	f.mu.Lock()
	f.submits++
	f.mu.Unlock()
	return ports.RunOutput{RunID: "run-1", Disposition: "ACCEPTED"}, nil
}

func (f *fakeRT) Resume(_ context.Context, _ string, runID, taskID, decision, _ string) (string, string, error) {
	f.mu.Lock()
	f.resumes = append(f.resumes, runID+":"+taskID+":"+decision)
	f.mu.Unlock()
	return "RESUMED", "ok", nil
}

func newSvc(t *testing.T, replyURL string) (*Service, *fakeStore, *fakeRT) {
	t.Helper()
	box, err := secret.New("test-key-material")
	if err != nil {
		t.Fatal(err)
	}
	creds := `{"signing_secret":"whsec","reply_url":"` + replyURL + `"}`
	sealed, _ := box.SealString(creds)
	store := &fakeStore{ch: &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook",
		WebhookID: "w1", Status: "active", CredentialsJSON: sealed}, dedup: map[string]bool{}}
	rt := &fakeRT{}
	svc := New(store, box, &fakeDir{}, rt, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
	return svc, store, rt
}

func signedWebhook(body string) *http.Request {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("whsec"))
	mac.Write([]byte(ts + "." + body))
	r := httptest.NewRequest(http.MethodPost, "/im/v1/webhook/webhook/w1", strings.NewReader(body))
	r.Header.Set("X-StaffBot-Timestamp", ts)
	r.Header.Set("X-StaffBot-Signature", hex.EncodeToString(mac.Sum(nil)))
	return r
}

func TestWebhookDedupTenReplays(t *testing.T) {
	var got []string
	mu := sync.Mutex{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		got = append(got, body["text"].(string))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"id":"m1"}`))
	}))
	defer srv.Close()
	svc, _, rt := newSvc(t, srv.URL)

	body := `{"event_id":"e1","user_id":"u1","chat_id":"c1","text":"你好"}`
	for i := 0; i < 10; i++ {
		status, _, err := svc.HandleWebhook(context.Background(), "webhook", "w1", signedWebhook(body), []byte(body))
		if err != nil || status != 200 {
			t.Fatalf("replay %d: %d %v", i, status, err)
		}
	}
	if rt.submits != 1 {
		t.Fatalf("10 次重放应只受理 1 次，实际 %d", rt.submits)
	}

	// 出站由事件消费者触发：同一事件投递两次，只应回复一次（im.delivery_dedup 语义）。
	event := []byte(`{"type":"run.succeeded","tenant_id":"t1","run_id":"run-1","seq":7,"data":{"outputs":{"answer":"完成"}}}`)
	if err := svc.HandleRunEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleRunEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "完成" {
		t.Fatalf("出站消息: %v", got)
	}
}

func TestActionResumesRun(t *testing.T) {
	svc, _, rt := newSvc(t, "http://127.0.0.1:1")
	body := `{"event_id":"a1","user_id":"u1","chat_id":"c1","action":{"run_id":"run-9","task_id":"task-9","decision":"approve"}}`
	status, payload, err := svc.HandleWebhook(context.Background(), "webhook", "w1", signedWebhook(body), []byte(body))
	if err != nil || status != 200 {
		t.Fatalf("action: %d %v", status, err)
	}
	if p, _ := payload.(map[string]any); p["result"] != "RESUMED" {
		t.Fatalf("payload: %v", payload)
	}
	if len(rt.resumes) != 1 || rt.resumes[0] != "run-9:task-9:approve" {
		t.Fatalf("resume: %v", rt.resumes)
	}
}

// stubAdapter 用来单测能力降级（不依赖具体平台报文）。
type stubAdapter struct {
	thread bool
	last   adapter.OutboundMsg
}

func (s *stubAdapter) Provider() string { return "stub" }
func (s *stubAdapter) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{Cards: true, Buttons: true, Thread: s.thread}
}
func (s *stubAdapter) VerifyAndParse(*http.Request, []byte, adapter.ChannelConfig) (*adapter.InboundEvent, error) {
	return nil, nil
}
func (s *stubAdapter) RenderAndSend(_ context.Context, _ adapter.ChannelConfig, msg adapter.OutboundMsg) (adapter.MessageRef, error) {
	s.last = msg
	return adapter.MessageRef{ProviderMessageID: "m1"}, nil
}

func TestThreadDegradationVisible(t *testing.T) {
	box, _ := secret.New("k")
	store := &fakeStore{ch: &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "stub"}, dedup: map[string]bool{}}
	sa := &stubAdapter{thread: false}
	svc := New(store, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(sa), "t1", "http://gw", nil)
	ev := &adapter.InboundEvent{ProviderEventID: "m-1", Kind: "message", ChatID: "c1", ThreadID: "th1", UserID: "u1"}
	svc.reply(context.Background(), sa, adapter.ChannelConfig{}, store.ch, ev, adapter.OutboundMsg{Text: "hi"}, "run-1")
	if sa.last.ReplyTo != "m-1" || !strings.Contains(sa.last.Degraded, "不支持话题") {
		t.Fatalf("降级未标注: %+v", sa.last)
	}
}

// 回归：只改 status 的部分更新必须保留 provider/provider_tenant_id/凭据。
func TestUpsertChannelPartialUpdateKeepsIdentity(t *testing.T) {
	box, _ := secret.New("k")
	sealed, _ := box.SealString(`{"signing_secret":"s"}`)
	st := &fakeStore{ch: &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook",
		ProviderTenantID: "acme", WebhookID: "w1", Status: "active", CredentialsJSON: sealed}, dedup: map[string]bool{}}
	svc := New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
	ch, err := svc.UpsertChannel(context.Background(), ports.ChannelUpsert{TenantID: "t1", ChannelID: "ch-1", Status: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Provider != "webhook" || ch.ProviderTenantID != "acme" || ch.Status != "disabled" {
		t.Fatalf("identity lost: %+v", ch)
	}
	plain, err := box.OpenString(ch.CredentialsJSON)
	if err != nil || plain != `{"signing_secret":"s"}` {
		t.Fatalf("credentials lost: %q err=%v", plain, err)
	}
}

// 回归：HandleRunEvent 消费 run.node.delta 经 Coalescer 刷出初始卡与 patch，终态 run.succeeded 原地更新不重复发消息。
func TestHandleRunEventStreamingDelta(t *testing.T) {
	var mu sync.Mutex
	var actions []string
	var lastText string
	fakeIM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		act, _ := body["action"].(string)
		if act == "" {
			act = "send"
		}
		actions = append(actions, act)
		lastText, _ = body["text"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message_id":"om_stream_1"}`))
	}))
	defer fakeIM.Close()

	box, _ := secret.New("k")
	creds, _ := box.SealString(`{"signing_secret":"s","reply_url":"` + fakeIM.URL + `"}`)
	st := &fakeStore{
		ch:     &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook", Status: "active", CredentialsJSON: creds},
		dedup:  map[string]bool{},
		routes: map[string]*domain.RunRoute{"run-s1": {RunID: "run-s1", TenantID: "t1", ChannelID: "ch-1", Provider: "webhook", ChatID: "c1"}},
	}
	svc := New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
	svc.Coalescer = stream.NewCoalescer(stream.Options{FlushChars: 4, FlushInterval: 50 * time.Millisecond})

	for _, raw := range []string{
		`{"type":"run.node.delta","run_id":"run-s1","seq":1,"data":{"delta":"第一段话"}}`,
		`{"type":"run.node.delta","run_id":"run-s1","seq":2,"data":{"delta":"第二段话"}}`,
		`{"type":"run.succeeded","run_id":"run-s1","seq":3,"data":{"outputs":{"answer":"第一段话第二段话"}}}`,
	} {
		if err := svc.HandleRunEvent(context.Background(), []byte(raw)); err != nil {
			t.Fatalf("HandleRunEvent(%s): %v", raw, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// 1 次初始 send + 2 次 patch（含终态原地更新），无重复 send
	if len(actions) != 3 || actions[0] != "send" || actions[1] != "patch" || actions[2] != "patch" {
		t.Fatalf("unexpected actions: %#v", actions)
	}
	if lastText != "第一段话第二段话" {
		t.Fatalf("unexpected final text: %q", lastText)
	}
}

// newEventSvc 构造带 run_route 的 im-gateway 服务：出站全部指向 fakeIM。
func newEventSvc(t *testing.T, replyURL, runID string) *Service {
	t.Helper()
	box, err := secret.New("k")
	if err != nil {
		t.Fatal(err)
	}
	creds, _ := box.SealString(`{"signing_secret":"s","reply_url":"` + replyURL + `"}`)
	st := &fakeStore{
		ch:     &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook", Status: "active", CredentialsJSON: creds},
		dedup:  map[string]bool{},
		routes: map[string]*domain.RunRoute{runID: {RunID: runID, TenantID: "t1", ChannelID: "ch-1", Provider: "webhook", ChatID: "c1"}},
	}
	return New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
}

type sentMsg struct {
	Action string
	Text   string
	Card   *adapter.Card
}

// captureIM 启动一个记录出站报文的假渠道。
func captureIM(t *testing.T) (string, func() []sentMsg) {
	t.Helper()
	var mu sync.Mutex
	var got []sentMsg
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string        `json:"action"`
			Text   string        `json:"text"`
			Card   *adapter.Card `json:"card"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		act := body.Action
		if act == "" {
			act = "send"
		}
		mu.Lock()
		got = append(got, sentMsg{Action: act, Text: body.Text, Card: body.Card})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message_id":"om_1"}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []sentMsg {
		mu.Lock()
		defer mu.Unlock()
		return append([]sentMsg{}, got...)
	}
}

// W2.3：run.resumed(decision=timeout) 必须渲染成零按钮的“已超时”卡片，禁止重复点击生效。
func TestHandleRunEventTimeoutUpdatesCard(t *testing.T) {
	url, sent := captureIM(t)
	svc := newEventSvc(t, url, "run-to")
	raw := `{"type":"run.resumed","run_id":"run-to","seq":9,"trace_id":"tr-1","data":{"node_id":"n_appr","task_id":"run-to:n_appr","decision":"timeout"}}`
	if err := svc.HandleRunEvent(context.Background(), []byte(raw)); err != nil {
		t.Fatal(err)
	}
	msgs := sent()
	if len(msgs) != 1 {
		t.Fatalf("want 1 message, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Card == nil || !strings.Contains(msgs[0].Card.Title, "已超时") {
		t.Fatalf("应发已超时卡片: %+v", msgs[0])
	}
	if len(msgs[0].Card.Buttons) != 0 {
		t.Fatalf("已超时卡片不得带按钮: %+v", msgs[0].Card.Buttons)
	}
	// 普通人工恢复不应额外发消息（审批卡已经发过）。
	if err := svc.HandleRunEvent(context.Background(),
		[]byte(`{"type":"run.resumed","run_id":"run-to","seq":10,"data":{"decision":"approve"}}`)); err != nil {
		t.Fatal(err)
	}
	if n := len(sent()); n != 1 {
		t.Fatalf("非超时恢复不得重复发卡，实际 %d 条", n)
	}
}

// W2.4：暂停前后 seq 严格连续、审批卡不重复、恢复后卡片保留尾部增量（无重复段落）。
func TestStreamingPauseResumeNoDuplicateAndIdempotent(t *testing.T) {
	url, sent := captureIM(t)
	svc := newEventSvc(t, url, "run-pr")
	svc.Coalescer = stream.NewCoalescer(stream.Options{FlushInterval: time.Second, FlushChars: 480})

	events := []string{
		`{"type":"run.node.delta","run_id":"run-pr","seq":1,"data":{"delta":"前半段诊断结论"}}`,
		`{"type":"run.approval.required","run_id":"run-pr","seq":2,"data":{"task_id":"run-pr:n_appr","title":"需要人工确认","body":"前半段诊断结论","buttons":[{"id":"approve","text":"批准"},{"id":"deny","text":"拒绝"}]}}`,
	}
	for _, raw := range events {
		if err := svc.HandleRunEvent(context.Background(), []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	// at-least-once 重放：同 seq 再投两次，不得重复发卡。
	for _, raw := range events {
		if err := svc.HandleRunEvent(context.Background(), []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	afterPause := sent()
	if len(afterPause) != 2 {
		t.Fatalf("暂停阶段应 1 次正文 send + 1 次审批卡 send，实际 %d: %+v", len(afterPause), afterPause)
	}
	if afterPause[0].Text != "前半段诊断结论" {
		t.Fatalf("首段文本被改写: %q", afterPause[0].Text)
	}
	if afterPause[1].Card == nil || afterPause[1].Card.Title != "需要人工确认" {
		t.Fatalf("审批卡缺失: %+v", afterPause[1])
	}

	// 恢复后：seq 继续 3、4，终态原地更新并保留尾部增量。
	for _, raw := range []string{
		`{"type":"run.node.delta","run_id":"run-pr","seq":3,"data":{"delta":"后半段执行结果"}}`,
		`{"type":"run.succeeded","run_id":"run-pr","seq":4,"data":{"outputs":{"answer":"后半段执行结果"}}}`,
	} {
		if err := svc.HandleRunEvent(context.Background(), []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	msgs := sent()
	if len(msgs) != 3 {
		t.Fatalf("恢复后应新增 1 条终态消息，实际 %d: %+v", len(msgs), msgs)
	}
	final := msgs[2].Text
	if !strings.Contains(final, "后半段执行结果") {
		t.Fatalf("终态丢失尾部增量: %q", final)
	}
	if strings.Contains(final, "前半段诊断结论") {
		t.Fatalf("恢复后重复了暂停前段落: %q", final)
	}
}

// W2.6：run.failed 必须原地覆盖半截流式卡片（不新增消息），并带错误码 + trace 链接。
func TestHandleRunEventFailedOverwritesHalfStreamedCard(t *testing.T) {
	url, sent := captureIM(t)
	svc := newEventSvc(t, url, "run-fail")
	svc.Coalescer = stream.NewCoalescer(stream.Options{FlushInterval: time.Second, FlushChars: 4})

	if err := svc.HandleRunEvent(context.Background(),
		[]byte(`{"type":"run.node.delta","run_id":"run-fail","seq":1,"data":{"delta":"正在查询真空泵参数，只说到一半..."}}`)); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleRunEvent(context.Background(),
		[]byte(`{"type":"run.failed","run_id":"run-fail","seq":2,"trace_id":"tr-99","data":{"error_code":"SB-RUN-1003","node_id":"n_llm","message":"模型网关超时"}}`)); err != nil {
		t.Fatal(err)
	}
	msgs := sent()
	if len(msgs) != 2 || msgs[0].Action != "send" || msgs[1].Action != "patch" {
		t.Fatalf("应为 1 次初始 send + 1 次原地 patch，实际 %+v", msgs)
	}
	final := msgs[1]
	if !strings.Contains(final.Text, "SB-RUN-1003") || !strings.Contains(final.Text, "tr-99") ||
		!strings.Contains(final.Text, "/console/runs/run-fail") {
		t.Fatalf("终态卡片缺少错误码/trace 链接: %q", final.Text)
	}
	if final.Card == nil || !strings.Contains(final.Card.Title, "执行失败") || final.Card.Color != "red" {
		t.Fatalf("应渲染红色失败卡: %+v", final.Card)
	}
}

// W2.5：群聊仅 @ / `/` 命令触发 run；未绑定成员返回引导绑定卡片且绝不启动 run。
func TestGroupChatMentionRuleAndUnboundCard(t *testing.T) {
	box, err := secret.New("k")
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := box.SealString(`{"signing_secret":"s"}`)
	ch := &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "stub", Status: "active", CredentialsJSON: sealed}
	store := &fakeStore{ch: ch, dedup: map[string]bool{}}
	rt := &fakeRT{}
	im := &stubAdapter{thread: true}
	svc := New(store, box, &fakeDir{}, rt, adapter.NewRegistry(im), "t1", "http://gw", nil)
	cfg := adapter.ChannelConfig{ChannelID: "ch-1", TenantID: "t1", Provider: "stub"}

	msg := func(chatID, text string, mentioned bool) (*adapter.InboundEvent, int, any) {
		ev := adapter.InboundEvent{ProviderEventID: "m-" + chatID + text, Kind: "message",
			ChatID: chatID, ChatType: "group", Mentioned: mentioned, UserID: "u1", Text: text}
		status, payload, err := svc.handleMessage(context.Background(), im, cfg, ch, &ev)
		if err != nil {
			t.Fatalf("handleMessage(%q): %v", text, err)
		}
		return &ev, status, payload
	}

	// 1. 群聊未 @：忽略，不产生 run。
	_, status, payload := msg("group:g1", "帮我查一下真空泵温度", false)
	if status != 200 {
		t.Fatalf("status=%d", status)
	}
	if p, _ := payload.(map[string]any); p["reason"] != "group_not_mentioned" {
		t.Fatalf("应在群聊未 @ 时忽略: %v", payload)
	}
	if rt.submits != 0 {
		t.Fatalf("群聊未 @ 不得触发 run，实际 %d", rt.submits)
	}

	// 2. 群聊 @ 机器人：触发。
	ev, _, _ := msg("group:g1", "帮我查一下真空泵温度", true)
	if !ev.Mentioned {
		t.Fatal("包含 @ 的消息应标记 Mentioned")
	}
	if rt.submits != 1 {
		t.Fatalf("群聊 @ 后应触发 1 次 run，实际 %d", rt.submits)
	}

	// 3. 未绑定成员（渠道凭证 require_binding=true）：发引导绑定卡片，仍然不触发 run。
	cfg.Credentials = map[string]string{"require_binding": "true"}
	ev3 := &adapter.InboundEvent{ProviderEventID: "m-unbound", Kind: "message", ChatID: "u1", UserID: "u-unbound", Text: "你好"}
	if _, payload, err := svc.handleMessage(context.Background(), im, cfg, ch, ev3); err != nil {
		t.Fatal(err)
	} else if p, _ := payload.(map[string]any); p["reply"] != "bind_required" {
		t.Fatalf("未绑定应返回 bind_required: %v", payload)
	}
	if rt.submits != 1 {
		t.Fatalf("未绑定不得静默启动 run，实际 %d", rt.submits)
	}
	if im.last.Card == nil || im.last.Card.Title != "需要绑定企业账号" {
		t.Fatalf("应发绑定引导卡片: %+v", im.last)
	}
	if len(im.last.Card.Buttons) != 1 || im.last.Card.Buttons[0].ID != "bind_account" {
		t.Fatalf("绑定卡片按钮缺失: %+v", im.last.Card.Buttons)
	}
	if !strings.Contains(im.last.Card.Body, "禁止静默使用服务账号") {
		t.Fatalf("绑定卡片必须显式说明不做静默降级: %q", im.last.Card.Body)
	}

	// 4. Service.RequireBinding 开关同样生效。
	svc.RequireBinding = true
	cfg.Credentials = nil
	ev4 := &adapter.InboundEvent{ProviderEventID: "m-unbound-2", Kind: "message", ChatID: "u2", UserID: "u-unbound-2", Text: "你好"}
	if _, _, err := svc.handleMessage(context.Background(), im, cfg, ch, ev4); err != nil {
		t.Fatal(err)
	}
	if rt.submits != 1 {
		t.Fatalf("RequireBinding 未生效，submits=%d", rt.submits)
	}
}

// IM 里 /mode：查看当前模式、切换、reset；未绑定成员必须先绑定。
func TestSlashModeCommand(t *testing.T) {
	st := &fakeStore{ch: &domain.Channel{ID: "c1", TenantID: "t1", Provider: "webhook"}}
	st.bindings = map[string]*domain.Binding{"u1": {MemberID: "m1", ProviderUserID: "u1", ChannelID: "c1"}}
	dir := &fakeDir{}
	rt := &fakeRT{}
	box, _ := secret.New("test-key-material")
	svc := New(st, box, dir, rt, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)

	send := func(text, user string) (int, any) {
		ev := &adapter.InboundEvent{ProviderEventID: "e-" + text, Kind: "message", UserID: user, ChatID: "c1", Text: text}
		status, payload, _ := svc.handleMessage(context.Background(), adapter.Webhook{},
			adapter.ChannelConfig{ChannelID: "c1", TenantID: "t1"}, st.ch, ev)
		return status, payload
	}

	// 1) 查看：默认来自创建者
	if status, payload := send("/mode", "u1"); status != 200 || payload.(map[string]any)["mode"] != "default" {
		t.Fatalf("查看模式失败: %d %v", status, payload)
	}
	// 2) 切换为 accept_edits：写自己的覆盖，且不触发 run
	before := rt.count()
	if _, payload := send("/mode accept_edits", "u1"); payload.(map[string]any)["mode"] != "accept_edits" {
		t.Fatalf("切换失败: %v", payload)
	}
	if rt.count() != before {
		t.Fatal("/mode 不应触发 run")
	}
	// 2.5) 切完之后的普通消息，必须把「我的模式」透传给 runtime
	before = rt.count()
	_, _ = send("帮我看看昨天的告警", "u1")
	if rt.count() != before+1 {
		t.Fatal("普通消息应触发一次 turn")
	}
	if rt.lastMode != "accept_edits" {
		t.Fatalf("提交时应带上生效模式，得到 %q", rt.lastMode)
	}

	// 3) 再查看应是「我的设置」
	if _, payload := send("/mode", "u1"); payload.(map[string]any)["overridden"] != true {
		t.Fatalf("应标记为我的设置: %v", payload)
	}
	// 4) reset 回到创建者默认
	if _, payload := send("/mode reset", "u1"); payload.(map[string]any)["mode"] != "default" {
		t.Fatalf("reset 应回到 default: %v", payload)
	}
	// 5) 未绑定成员：给绑定提示，不写设置
	if _, payload := send("/mode plan", "u-unbound"); payload.(map[string]any)["reply"] != "bind_required" {
		t.Fatalf("未绑定应提示绑定: %v", payload)
	}
}

// REG-ALL #1 的投递侧：去重标记必须写在投递成功之后。
// 崩溃窗口（投递失败 / 进程在 208 与 271 之间挂掉）不允许永久丢终态卡片：
// 重投时 IsDelivered 必须仍为 false，第二次投递必须真的发生。
func TestDeliveryDedupOnlyAfterSuccessfulSend(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		shouldFail := fail
		mu.Unlock()
		if shouldFail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message_id":"om_1"}`))
	}))
	defer srv.Close()

	box, _ := secret.New("k")
	creds, _ := box.SealString(`{"signing_secret":"s","reply_url":"` + srv.URL + `"}`)
	st := &fakeStore{
		ch:     &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook", Status: "active", CredentialsJSON: creds},
		dedup:  map[string]bool{},
		routes: map[string]*domain.RunRoute{"run-d1": {RunID: "run-d1", TenantID: "t1", ChannelID: "ch-1", Provider: "webhook", ChatID: "c1"}},
	}
	svc := New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
	ev := []byte(`{"type":"run.succeeded","run_id":"run-d1","seq":7,"data":{"outputs":{"answer":"终态答案"}}}`)

	// 第一次投递失败：必须返回 error 触发 MQ 重投，且绝不能写去重标记。
	if err := svc.HandleRunEvent(context.Background(), ev); err == nil {
		t.Fatal("投递失败必须返回 error（否则 MQ 不会重投）")
	}
	if delivered, _ := st.IsDelivered(context.Background(), "run-d1", 7); delivered {
		t.Fatal("投递失败不能写去重标记：否则重投会被当成已投递，终态卡片永久丢失")
	}

	// 第二次（模拟重投）：真的再投一次并成功。
	mu.Lock()
	fail = false
	mu.Unlock()
	if err := svc.HandleRunEvent(context.Background(), ev); err != nil {
		t.Fatalf("重投应成功: %v", err)
	}
	if delivered, _ := st.IsDelivered(context.Background(), "run-d1", 7); !delivered {
		t.Fatal("投递成功后必须写去重标记")
	}

	// 第三次：真重复，不再调用渠道。
	before := calls
	if err := svc.HandleRunEvent(context.Background(), ev); err != nil {
		t.Fatalf("重复事件应静默 ack: %v", err)
	}
	if calls != before {
		t.Fatalf("已投递的事件不应再次调用渠道：calls %d → %d", before, calls)
	}
	if calls != 2 {
		t.Fatalf("应恰好投递两次（失败一次 + 成功一次），实际 %d", calls)
	}
}

// P1-11：群聊命中受限资料时，群里只留脱敏提示，完整回答定向私聊给提问人。
func TestRestrictedGroupAnswerGoesPrivate(t *testing.T) {
	url, sent := captureIM(t)
	box, _ := secret.New("k")
	creds, _ := box.SealString(`{"signing_secret":"s","reply_url":"` + url + `"}`)
	st := &fakeStore{
		ch:       &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook", Status: "active", CredentialsJSON: creds},
		dedup:    map[string]bool{},
		routes:   map[string]*domain.RunRoute{"run-r1": {RunID: "run-r1", TenantID: "t1", ChannelID: "ch-1", Provider: "webhook", ChatID: "group-chat", MemberID: "m1"}},
		bindings: map[string]*domain.Binding{"m1": {MemberID: "m1", ProviderUserID: "open-id-1", ChannelID: "ch-1"}},
	}
	st.MemberByIDFunc = func(_, _, memberID string) (*domain.Binding, error) {
		if b, ok := st.bindings[memberID]; ok {
			return b, nil
		}
		return nil, domain.ErrNotFound
	}
	svc := New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)

	err := svc.HandleRunEvent(context.Background(), []byte(
		`{"type":"run.succeeded","run_id":"run-r1","seq":9,"data":{"restricted":true,"outputs":{"answer":"受限文档原文：真空泵型号 X"}}}`))
	if err != nil {
		t.Fatalf("HandleRunEvent: %v", err)
	}
	msgs := sent()
	if len(msgs) != 2 {
		t.Fatalf("应发 2 条（群里脱敏提示 + 私聊完整回答），实际 %d: %+v", len(msgs), msgs)
	}
	var group, dm *sentMsg
	for i := range msgs {
		if strings.Contains(msgs[i].Text, "受限文档原文") {
			dm = &msgs[i]
		} else {
			group = &msgs[i]
		}
	}
	if group == nil || !strings.Contains(group.Text, "已私聊发给您") {
		t.Fatalf("群消息必须是脱敏提示: %+v", group)
	}
	if dm == nil {
		t.Fatal("完整回答必须私聊送达")
	}
	if st.lastDMID != "open-id-1" {
		t.Fatalf("私聊必须发给提问人的 provider_user_id，实际 %q", st.lastDMID)
	}
}

// 私聊不可用时必须在群里明说（禁止假装已发送）。
func TestRestrictedAnswerFallbackVisible(t *testing.T) {
	url, sent := captureIM(t)
	box, _ := secret.New("k")
	creds, _ := box.SealString(`{"signing_secret":"s","reply_url":"` + url + `"}`)
	st := &fakeStore{
		ch:     &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook", Status: "active", CredentialsJSON: creds},
		dedup:  map[string]bool{},
		routes: map[string]*domain.RunRoute{"run-r2": {RunID: "run-r2", TenantID: "t1", ChannelID: "ch-1", Provider: "webhook", ChatID: "group-chat", MemberID: "m-unbound"}},
	}
	svc := New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
	if err := svc.HandleRunEvent(context.Background(), []byte(
		`{"type":"run.succeeded","run_id":"run-r2","seq":3,"data":{"restricted":true,"outputs":{"answer":"敏感内容"}}}`)); err != nil {
		t.Fatal(err)
	}
	msgs := sent()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text+msgs[0].Card.Body, "没有绑定 IM 身份") {
		t.Fatalf("未绑定成员必须看到明确失败原因（不静默）: %+v", msgs)
	}
}

// 群聊命中受限资料后，禁止再把任何正文流进群（只在终态走私聊）。
func TestRestrictedRunBlocksGroupDeltas(t *testing.T) {
	url, sent := captureIM(t)
	box, _ := secret.New("k")
	creds, _ := box.SealString(`{"signing_secret":"s","reply_url":"` + url + `"}`)
	st := &fakeStore{
		ch:    &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook", Status: "active", CredentialsJSON: creds},
		dedup: map[string]bool{},
		routes: map[string]*domain.RunRoute{"run-r3": {RunID: "run-r3", TenantID: "t1", ChannelID: "ch-1",
			Provider: "webhook", ChatID: "group-chat", MemberID: "m1"}},
		bindings: map[string]*domain.Binding{"m1": {MemberID: "m1", ProviderUserID: "open-id-1", ChannelID: "ch-1"}},
	}
	st.MemberByIDFunc = func(_, _, memberID string) (*domain.Binding, error) {
		if b, ok := st.bindings[memberID]; ok {
			return b, nil
		}
		return nil, domain.ErrNotFound
	}
	svc := New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
	svc.Coalescer = stream.NewCoalescer(stream.Options{FlushChars: 4, FlushInterval: 20 * time.Millisecond})

	// 先标受限，再发 delta：群里一条正文都不能出现。
	if err := svc.HandleRunEvent(context.Background(), []byte(
		`{"type":"run.knowledge.restricted","run_id":"run-r3","seq":2,"data":{"tool":"knowledge.search"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleRunEvent(context.Background(), []byte(
		`{"type":"run.node.delta","run_id":"run-r3","seq":3,"data":{"delta":"受限文档原文：真空泵型号 X"}}`)); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 0 {
		t.Fatalf("受限 run 的正文绝不能流进群: %+v", got)
	}
	// 终态：群里只留脱敏提示，正文走私聊。
	if err := svc.HandleRunEvent(context.Background(), []byte(
		`{"type":"run.succeeded","run_id":"run-r3","seq":4,"data":{"restricted":true,"outputs":{"answer":"受限文档原文：真空泵型号 X"}}}`)); err != nil {
		t.Fatal(err)
	}
	msgs := sent()
	if len(msgs) != 2 {
		t.Fatalf("终态应发群内提示 + 私聊正文: %+v", msgs)
	}
}

// 终态卡片必须显式披露截断与降级（禁止静默成功 / 静默降级）。
func TestSucceededEventDisclosesTruncatedAndDegraded(t *testing.T) {
	msg, err := eventMessage("run.succeeded", "run-1", "", []byte(
		`{"outputs":{"answer":"半截答案"},"truncated":true,"degraded":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.Text, "半截答案") {
		t.Fatalf("答复正文缺失: %q", msg.Text)
	}
	if !strings.Contains(msg.Text, "长度上限被截断") {
		t.Fatalf("截断未披露: %q", msg.Text)
	}
	if !strings.Contains(msg.Text, "部分工具能力暂不可用") {
		t.Fatalf("降级未披露: %q", msg.Text)
	}
	// 正常答复不得被附加任何提示。
	msg, _ = eventMessage("run.succeeded", "run-2", "", []byte(`{"outputs":{"answer":"正常"}}`))
	if msg.Text != "正常" {
		t.Fatalf("正常答复不应附加提示: %q", msg.Text)
	}
}

// GroupTeam / BindGroupTeam：群↔部门绑定的测试替身（真实实现查 im.group_dept_binding）。
func (f *fakeStore) GroupTeam(_ context.Context, _, _, chatID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.groupTeams[chatID], nil
}

func (f *fakeStore) BindGroupTeam(_ context.Context, _, _, chatID, team, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.groupTeams == nil {
		f.groupTeams = map[string]string{}
	}
	if team == "" {
		delete(f.groupTeams, chatID)
		return nil
	}
	f.groupTeams[chatID] = team
	return nil
}

// 回归：delta 自带 restricted=true 时，即使 route 还没被标记，也绝不能把正文发进群。
//
// 这条挡住的是「投递顺序一乱，受限标记晚到，正文先流进群」的泄露路径 —— 正文明暗由
// **事件自身**决定（route.Restricted 只是兜底）。变异自证：删掉 `|| d.Restricted` 本用例红。
func TestStreamingDeltaRespectsInlineRestricted(t *testing.T) {
	var mu sync.Mutex
	var sent int
	fakeIM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		sent++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message_id":"om_r1"}`))
	}))
	defer fakeIM.Close()

	box, _ := secret.New("k")
	creds, _ := box.SealString(`{"signing_secret":"s","reply_url":"` + fakeIM.URL + `"}`)
	st := &fakeStore{
		ch:    &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "webhook", Status: "active", CredentialsJSON: creds},
		dedup: map[string]bool{},
		routes: map[string]*domain.RunRoute{
			// 注意：这里**不**把 route 标成 Restricted —— 全靠事件自带标记拦截。
			"run-r1": {RunID: "run-r1", TenantID: "t1", ChannelID: "ch-1", Provider: "webhook", ChatID: "c1"},
		},
	}
	svc := New(st, box, &fakeDir{}, &fakeRT{}, adapter.NewRegistry(adapter.Webhook{}), "t1", "http://gw", nil)
	svc.Coalescer = stream.NewCoalescer(stream.Options{FlushChars: 2, FlushInterval: 10 * time.Millisecond})

	if err := svc.HandleRunEvent(context.Background(), []byte(
		`{"type":"run.node.delta","run_id":"run-r1","seq":1,"data":{"delta":"受限正文泄露验证","restricted":true}}`)); err != nil {
		t.Fatalf("HandleRunEvent: %v", err)
	}
	// 给 Coalescer 足够时间真的 flush（如果它被错误地 push 进去，就会打到这里）。
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	got := sent
	mu.Unlock()
	if got != 0 {
		t.Fatalf("restricted delta 不得产生任何出站消息，实际 %d 条", got)
	}
	if !st.delivered["run-r1:1"] {
		t.Fatalf("受限 delta 仍应记为已投递（否则会被无限重投）: %v", st.delivered)
	}

	// 对照：同一 run 的普通 delta 必须照常送达（否则「全部拦掉」也能骗过上面那条）。
	if err := svc.HandleRunEvent(context.Background(), []byte(
		`{"type":"run.node.delta","run_id":"run-r1","seq":2,"data":{"delta":"正常内容ok"}}`)); err != nil {
		t.Fatalf("HandleRunEvent: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got = sent
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got == 0 {
		t.Fatal("普通 delta 必须照常送达（否则是误杀）")
	}
}
