package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"staffbot/contracts/dsl"
	"staffbot/services/runtime/domain"
	"staffbot/services/runtime/ports"
)

type fakeStore struct {
	mu       sync.Mutex
	runs     map[string]*domain.Run
	byKey    map[string]string
	events   map[string][]domain.Event
	cps      map[string][]*domain.Checkpoint
	pending  map[string]*domain.PendingApproval
	outbox   []domain.Outbox
	stale    []domain.Run
	runOrder []string
	convs    map[string]*domain.ConversationSummary
	memories []domain.UserMemory
	// cpErr 让 SaveCheckpoint 失败（快照落库失败必须 fail-closed）。
	cpErr error
}

func newFakeStore() *fakeStore {
	return &fakeStore{runs: map[string]*domain.Run{}, byKey: map[string]string{},
		events: map[string][]domain.Event{}, cps: map[string][]*domain.Checkpoint{},
		pending: map[string]*domain.PendingApproval{}, convs: map[string]*domain.ConversationSummary{}}
}

func (f *fakeStore) UnpublishedOutbox(context.Context, int) ([]domain.Outbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.Outbox{}, f.outbox...), nil
}

func (f *fakeStore) MarkOutboxPublished(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.outbox {
		if f.outbox[i].ID == id {
			f.outbox = append(f.outbox[:i], f.outbox[i+1:]...)
			return nil
		}
	}
	return nil
}

func (f *fakeStore) MarkOutboxFailed(_ context.Context, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.outbox {
		if f.outbox[i].ID == id {
			f.outbox[i].Attempts++
		}
	}
	return nil
}

func (f *fakeStore) StaleRuns(context.Context, time.Duration, int) ([]domain.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.Run{}, f.stale...), nil
}

func (f *fakeStore) CreateRun(_ context.Context, r *domain.Run) (*domain.Run, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := r.TenantID + "|" + r.IdempotencyKey
	if id, ok := f.byKey[k]; ok {
		return f.runs[id], false, nil
	}
	cp := *r
	f.runs[r.ID] = &cp
	f.byKey[k] = r.ID
	f.runOrder = append(f.runOrder, r.ID)
	return nil, true, nil
}

// 会话历史在 app 层只是只读转发，测试桩返回空即可（SQL 由集成测试覆盖）。
func (f *fakeStore) ConversationRuns(context.Context, string, string, string, string, int) ([]domain.ConversationRun, error) {
	return nil, nil
}

func (f *fakeStore) Conversations(context.Context, string, string, string, int) ([]domain.ConversationBrief, error) {
	return nil, nil
}

func (f *fakeStore) GetRun(_ context.Context, id string) (*domain.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (f *fakeStore) UpdateStatus(_ context.Context, id string, from []domain.Status, to domain.Status, version int64) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if !ok || r.Version != version {
		return 0, false, nil
	}
	for _, s := range from {
		if r.Status == s {
			r.Status = to
			r.Version++
			return r.Version, true, nil
		}
	}
	return 0, false, nil
}

func (f *fakeStore) Finish(_ context.Context, id string, status domain.Status, outputs []byte, code, detail string, version int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if !ok || r.Status != domain.Running || r.Version != version {
		return false, nil
	}
	r.Outputs, r.ErrorCode, r.ErrorDetail, r.Status = outputs, code, detail, status
	r.Version++
	return true, nil
}

func (f *fakeStore) AppendEvents(_ context.Context, evs []domain.Event) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(evs) == 0 {
		return 0, nil
	}
	runID := evs[0].RunID
	seen := map[int64]bool{}
	for _, e := range f.events[runID] {
		seen[e.Seq] = true
	}
	var max int64
	for _, e := range evs {
		if !seen[e.Seq] {
			f.events[runID] = append(f.events[runID], e)
		}
		if e.Seq > max {
			max = e.Seq
		}
	}
	f.runs[runID].LastSeq = max
	return max, nil
}

func (f *fakeStore) ListEvents(_ context.Context, runID string, from int64) ([]domain.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.Event
	for _, e := range f.events[runID] {
		if e.Seq > from {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeStore) SaveCheckpoint(_ context.Context, cp *domain.Checkpoint, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cpErr != nil {
		return f.cpErr
	}
	f.cps[cp.RunID] = append(f.cps[cp.RunID], cp)
	f.runs[cp.RunID].LastSeq = cp.Seq
	return nil
}

func (f *fakeStore) LatestCheckpoint(_ context.Context, runID string) (*domain.Checkpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.cps[runID]
	if len(list) == 0 {
		return nil, nil
	}
	return list[len(list)-1], nil
}

func (f *fakeStore) CreatePending(_ context.Context, p *domain.PendingApproval) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cpErr != nil {
		return f.cpErr
	}
	cp := *p
	f.pending[p.RunID+"|"+p.TaskID] = &cp
	return nil
}

func (f *fakeStore) PendingByTask(_ context.Context, runID, taskID string) (*domain.PendingApproval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pending[runID+"|"+taskID]
	if !ok {
		return nil, nil
	}
	cp := *p
	return &cp, nil
}

func (f *fakeStore) ListPendingInteractions(_ context.Context, runID string) ([]domain.PendingApproval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.PendingApproval
	for _, p := range f.pending {
		if p.RunID == runID {
			out = append(out, *p)
		}
	}
	return out, nil
}

func (f *fakeStore) DecidePending(_ context.Context, runID, taskID, status, decision, _ string, response []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pending[runID+"|"+taskID]
	if !ok || p.Status != "pending" {
		return false, nil
	}
	p.Status, p.Decision = status, decision
	if len(response) > 0 {
		p.ResponseJSON = response
	}
	return true, nil
}

func (f *fakeStore) ExpiredPending(_ context.Context, now time.Time, _ int) ([]domain.PendingApproval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.PendingApproval
	for _, p := range f.pending {
		if p.Status != "pending" {
			continue
		}
		if dl, err := time.Parse(time.RFC3339, p.Deadline); err == nil && !now.Before(dl) {
			out = append(out, *p)
		}
	}
	return out, nil
}

func (f *fakeStore) ListPending(_ context.Context, _, _, status string) ([]domain.PendingApproval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.PendingApproval
	for _, p := range f.pending {
		if status == "" || p.Status == status {
			out = append(out, *p)
		}
	}
	return out, nil
}

func (f *fakeStore) GetConversationSummary(_ context.Context, tenantID, employeeID, conversationKey string) (*domain.ConversationSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[tenantID+"|"+employeeID+"|"+conversationKey]
	if !ok {
		return nil, nil
	}
	cp := *c
	return &cp, nil
}

func (f *fakeStore) SaveConversationSummary(_ context.Context, sum *domain.ConversationSummary) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *sum
	f.convs[sum.TenantID+"|"+sum.EmployeeID+"|"+sum.ConversationKey] = &cp
	return nil
}

func (f *fakeStore) ListCompletedTurns(_ context.Context, tenantID, employeeID, conversationKey, excludeRunID string, limit int) ([]domain.TurnPair, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.TurnPair
	for _, id := range f.runOrder {
		r := f.runs[id]
		if r == nil || r.TenantID != tenantID || r.EmployeeID != employeeID || r.Status != domain.Succeeded || r.ID == excludeRunID {
			continue
		}
		var in runInputs
		_ = json.Unmarshal(r.Inputs, &in)
		if in.ConversationKey != conversationKey {
			continue
		}
		var outs map[string]any
		_ = json.Unmarshal(r.Outputs, &outs)
		ans, _ := outs["answer"].(string)
		out = append(out, domain.TurnPair{RunID: r.ID, UserText: in.Text, Assistant: ans})
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

type fakeDir struct {
	dsl   []byte
	hash  string
	owner string
}

func (d fakeDir) GetVersion(_ context.Context, employeeID, versionID string) (*ports.Snapshot, error) {
	return &ports.Snapshot{EmployeeID: employeeID, VersionID: "v1", Version: 1, DSLHash: d.hash, DSL: d.dsl, OwnerID: d.owner}, nil
}

type fakeLLM struct{}

func (fakeLLM) Chat(_ context.Context, req dsl.LLMRequest) (dsl.LLMResult, error) {
	return dsl.LLMResult{Text: "已确认:" + req.Prompt, Tokens: 12}, nil
}

// approvalDir：写工具（memory.*）必须人工审批的规格；配合 approvalLLM 的第一轮工具调用触发挂起。
func approvalDir(t *testing.T) fakeDir {
	t.Helper()
	return agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Memory.LongTermEnabled = true
		s.Guardrails.ApprovalRules = []dsl.ApprovalRule{{ToolPattern: "memory.*", Action: "require_approval"}}
	})
}

// approvalLLM 第一轮发起一次 memory.remember（会被审批门拦下），第二轮给最终答案。
func approvalLLM() *scriptLLM {
	return &scriptLLM{results: []dsl.LLMResult{
		{ToolCalls: []dsl.ToolCall{{ID: "c1", Name: "memory.remember", Arguments: `{"fact":"偏好表格"}`}}, Tokens: 5},
		{Text: "已按你的偏好处理。", Tokens: 4},
	}}
}

func newSvc(t *testing.T, store *fakeStore, dir fakeDir) *Service {
	t.Helper()
	return newSvcWithLLM(t, store, dir, fakeLLM{})
}

func newSvcWithLLM(t *testing.T, store *fakeStore, dir fakeDir, llm ports.ModelGateway) *Service {
	t.Helper()
	s := New(store, dir, llm, nil, nil)
	s.Now = func() time.Time { return time.UnixMilli(1763500000000) }
	return s
}

// plainSpecDir 是「无工具、无审批」的最小规格：纯文本收敛用例共用。
func plainSpecDir(t *testing.T) fakeDir {
	t.Helper()
	return agentSpecDir(t, func(s *dsl.AgentSpec) {
		s.Knowledge = dsl.AgentKnowledgeConfig{}
		s.Memory = dsl.AgentMemoryConfig{Enabled: false}
	})
}

func waitStatus(t *testing.T, store *fakeStore, runID string, want ...domain.Status) *domain.Run {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, err := store.GetRun(context.Background(), runID)
		if err == nil {
			for _, w := range want {
				if r.Status == w {
					return r
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := store.GetRun(context.Background(), runID)
	t.Fatalf("run %s 未达到 %v，当前 %v", runID, want, r.Status)
	return nil
}

func TestSubmitTurnIdempotentConcurrent(t *testing.T) {
	store := newFakeStore()
	svc := newSvcWithLLM(t, store, approvalDir(t), approvalLLM())
	var wg sync.WaitGroup
	ids := make([]string, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out, err := svc.SubmitTurn(context.Background(), SubmitInput{
				TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "same-key", Text: "你好", Source: "console", Principal: []byte(`{}`),
			})
			if err != nil {
				t.Errorf("submit %d: %v", i, err)
				return
			}
			ids[i] = out.RunID
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || id == "" {
			t.Fatalf("不同 run_id: %v", ids)
		}
	}
	if len(store.runs) != 1 {
		t.Fatalf("want 1 run, got %d", len(store.runs))
	}
}

func TestPauseAndResumeSurvivesRestart(t *testing.T) {
	store := newFakeStore()
	dir := approvalDir(t)
	svc := newSvcWithLLM(t, store, dir, approvalLLM())
	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k1", Text: "建单", Source: "console", Principal: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	run := waitStatus(t, store, out.RunID, domain.Paused)
	if run.LastSeq == 0 {
		t.Fatal("paused run 没有事件")
	}
	cp, _ := store.LatestCheckpoint(context.Background(), out.RunID)
	if cp == nil {
		t.Fatal("缺少 checkpoint")
	}
	var st dsl.HarnessState
	if err := json.Unmarshal(cp.State, &st); err != nil || len(st.Messages) == 0 || st.Pending == nil {
		t.Fatalf("checkpoint state 非法: %v %+v", err, st)
	}
	pending, _ := store.ListPending(context.Background(), "t1", "", "pending")
	if len(pending) != 1 {
		t.Fatalf("want 1 pending, got %d", len(pending))
	}
	taskID := pending[0].TaskID

	// 模拟进程重启：新 Service 实例，只依赖 DB（此处为同一 store）。
	svc2 := newSvc(t, store, dir)
	resOut, err := svc2.Resume(context.Background(), ResumeInput{RunID: out.RunID, TaskID: taskID, Decision: "approve", DecidedBy: "u_admin"})
	if err != nil || resOut.Result != "RESUMED" {
		t.Fatalf("resume: %+v err=%v", resOut, err)
	}
	run = waitStatus(t, store, out.RunID, domain.Succeeded)
	if len(run.Outputs) == 0 {
		t.Fatal("缺少 outputs")
	}
	// 双击：第二次必须 DUPLICATE。
	again, _ := svc2.Resume(context.Background(), ResumeInput{RunID: out.RunID, TaskID: taskID, Decision: "approve"})
	if again.Result != "DUPLICATE" {
		t.Fatalf("double resume: %+v", again)
	}
	// seq 连续且无重复。
	evs, _ := store.ListEvents(context.Background(), out.RunID, 0)
	for i := 1; i < len(evs); i++ {
		if evs[i].Seq != evs[i-1].Seq+1 {
			t.Fatalf("seq gap: %d -> %d", evs[i-1].Seq, evs[i].Seq)
		}
	}
}

func TestResumeDenyPath(t *testing.T) {
	store := newFakeStore()
	svc := newSvcWithLLM(t, store, approvalDir(t), approvalLLM())
	out, _ := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k2", Text: "x", Source: "console", Principal: []byte(`{}`),
	})
	waitStatus(t, store, out.RunID, domain.Paused)
	pending, _ := store.ListPending(context.Background(), "t1", "", "pending")
	res, _ := svc.Resume(context.Background(), ResumeInput{RunID: out.RunID, TaskID: pending[0].TaskID, Decision: "deny"})
	if res.Result != "RESUMED" {
		t.Fatalf("deny resume: %+v", res)
	}
	run := waitStatus(t, store, out.RunID, domain.Succeeded, domain.Failed)
	evs, _ := store.ListEvents(context.Background(), out.RunID, 0)
	var resumed bool
	for _, e := range evs {
		if e.Type == "run.resumed" {
			resumed = true
		}
	}
	if !resumed || run.Status != domain.Succeeded {
		t.Fatalf("deny 分支未正确恢复: %v", run.Status)
	}
}

type streamingLLM struct{}

func (streamingLLM) Chat(_ context.Context, req dsl.LLMRequest) (dsl.LLMResult, error) {
	chunks := []string{"流式", "片1", "片2"}
	for _, ch := range chunks {
		if req.OnDelta != nil {
			req.OnDelta(ch)
		}
	}
	return dsl.LLMResult{Text: "流式片1片2", Tokens: 12}, nil
}

// 回归：runtime 通过 OnDelta 实时发射多条 run.node.delta，seq 严格连续且无重复。
func TestRuntimeStreamingDelta(t *testing.T) {
	store := newFakeStore()
	svc := New(store, plainSpecDir(t), streamingLLM{}, nil, nil)

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-stream-1", Text: "hello", Source: "im", Principal: []byte(`{}`),
	})
	if err != nil || out.Disposition != "ACCEPTED" {
		t.Fatalf("submit: %+v err=%v", out, err)
	}
	waitStatus(t, store, out.RunID, domain.Succeeded)

	evs, _ := store.ListEvents(context.Background(), out.RunID, 0)
	deltas := 0
	for i, e := range evs {
		if i > 0 && e.Seq != evs[i-1].Seq+1 {
			t.Fatalf("seq gap: %d -> %d", evs[i-1].Seq, e.Seq)
		}
		if e.Type == "run.node.delta" {
			deltas++
		}
	}
	if deltas != 3 {
		t.Fatalf("want 3 streamed run.node.delta events, got %d", deltas)
	}
}

// W2.3：30s sweeper 扫到超期待办 → 按 timeout 收口（工具不执行）→ 模型继续给出答复；
// 随后人工点击必须拿到 EXPIRED，二次清扫不再推进。
func TestApprovalSweeperTimeoutAndExpiredClick(t *testing.T) {
	store := newFakeStore()
	svc := newSvcWithLLM(t, store, approvalDir(t), approvalLLM())
	base := svc.Now()
	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-timeout",
		ConversationKey: "conv-timeout", Text: "记住我的偏好", Source: "im", Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil || out.Disposition != "ACCEPTED" {
		t.Fatalf("submit: %+v err=%v", out, err)
	}
	waitStatus(t, store, out.RunID, domain.Paused)
	pendingList, _ := store.ListPending(context.Background(), "t1", "", "pending")
	if len(pendingList) != 1 {
		t.Fatalf("want 1 pending, got %d", len(pendingList))
	}
	taskID := pendingList[0].TaskID
	if n := svc.SweepExpiredApprovalsOnce(context.Background()); n != 0 {
		t.Fatalf("未到期不应清扫，实际 %d", n)
	}

	// 时间推进到 24h 之后：待办过期，审批按拒绝收口，run 继续走完。
	svc.Now = func() time.Time { return base.Add(25 * time.Hour) }
	if n := svc.SweepExpiredApprovalsOnce(context.Background()); n != 1 {
		t.Fatalf("应清扫 1 条，实际 %d", n)
	}
	run := waitStatus(t, store, out.RunID, domain.Succeeded, domain.Failed)
	if run.Status != domain.Succeeded || len(run.Outputs) == 0 {
		t.Fatalf("超时后应由模型收口并产出 outputs: %s/%s", run.Status, run.ErrorDetail)
	}
	if n := svc.SweepExpiredApprovalsOnce(context.Background()); n != 0 {
		t.Fatalf("二次清扫应 0 条，实际 %d", n)
	}
	pending, _ := store.PendingByTask(context.Background(), out.RunID, taskID)
	if pending == nil || pending.Status != "expired" {
		t.Fatalf("待办应为 expired: %+v", pending)
	}
	// 超时后人工再点卡片：必须 EXPIRED。
	again, err := svc.Resume(context.Background(), ResumeInput{
		RunID: out.RunID, TaskID: taskID, Decision: "approve", DecidedBy: "u_admin", Force: true,
	})
	if err != nil || again.Result != "EXPIRED" {
		t.Fatalf("超时后点击应 EXPIRED: %+v err=%v", again, err)
	}
}

// serialLLM 第一次调用会阻塞，直到测试放行；记录每次调用的时间区间用于判定串行。
type serialLLM struct {
	mu        sync.Mutex
	calls     int
	intervals [][2]time.Time
	first     chan struct{}
	release   chan struct{}
}

func newSerialLLM() *serialLLM {
	return &serialLLM{first: make(chan struct{}), release: make(chan struct{})}
}

func (s *serialLLM) Chat(_ context.Context, _ dsl.LLMRequest) (dsl.LLMResult, error) {
	s.mu.Lock()
	s.calls++
	n := s.calls
	start := time.Now()
	s.mu.Unlock()
	if n == 1 {
		close(s.first)
		<-s.release
	}
	s.mu.Lock()
	s.intervals = append(s.intervals, [2]time.Time{start, time.Now()})
	s.mu.Unlock()
	return dsl.LLMResult{Text: "ok", Tokens: 1}, nil
}

func (s *serialLLM) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// W2.5：同一 ConversationKey 的并发 turn 必须严格串行（第二个等第一个跑完才进 LLM）。
func TestConversationLeaseSerializesTurns(t *testing.T) {
	store := newFakeStore()
	llm := newSerialLLM()
	svc := newSvcWithLLM(t, store, plainSpecDir(t), llm)

	submit := func(key string) string {
		out, err := svc.SubmitTurn(context.Background(), SubmitInput{
			TenantID: "t1", EmployeeID: "e1", IdempotencyKey: key, ConversationKey: "conv-1",
			Text: "你好", Source: "im", Principal: []byte(`{}`),
		})
		if err != nil || out.Disposition != "ACCEPTED" {
			t.Fatalf("submit %s: %+v err=%v", key, out, err)
		}
		return out.RunID
	}

	runA := submit("ka")
	select {
	case <-llm.first:
	case <-time.After(2 * time.Second):
		t.Fatal("第一个 turn 未进入 LLM")
	}
	runB := submit("kb")

	// 第二个 turn 已被租约挡住：第一个还卡在 LLM 里时不得出现第二次调用。
	time.Sleep(150 * time.Millisecond)
	if n := llm.count(); n != 1 {
		t.Fatalf("同会话第二个 turn 抢跑了，LLM 调用次数 = %d", n)
	}

	close(llm.release)
	waitStatus(t, store, runA, domain.Succeeded)
	waitStatus(t, store, runB, domain.Succeeded)

	llm.mu.Lock()
	defer llm.mu.Unlock()
	if len(llm.intervals) != 2 {
		t.Fatalf("want 2 LLM calls, got %d", len(llm.intervals))
	}
	a, b := llm.intervals[0], llm.intervals[1]
	if a[0].Before(b[1]) && b[0].Before(a[1]) {
		t.Fatalf("同会话两个 turn 交叉执行: %v vs %v", a, b)
	}
}

// W2.3（并发边界）：人工点击先于 sweeper 到达时也必须按超时策略推进，不能把 run 卡在 paused。
func TestResumeAfterDeadlineBypassesSweeper(t *testing.T) {
	store := newFakeStore()
	svc := newSvcWithLLM(t, store, approvalDir(t), approvalLLM())
	base := svc.Now()
	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-click-late",
		ConversationKey: "conv-late", Text: "写操作", Source: "im", Principal: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, store, out.RunID, domain.Paused)
	pendingList, _ := store.ListPending(context.Background(), "t1", "", "pending")
	if len(pendingList) != 1 {
		t.Fatalf("want 1 pending, got %d", len(pendingList))
	}

	svc.Now = func() time.Time { return base.Add(25 * time.Hour) }
	res, err := svc.Resume(context.Background(), ResumeInput{
		RunID: out.RunID, TaskID: pendingList[0].TaskID, Decision: "approve", DecidedBy: "u_admin", Force: true,
	})
	if err != nil || res.Result != "EXPIRED" {
		t.Fatalf("超期点击应 EXPIRED: %+v err=%v", res, err)
	}
	run := waitStatus(t, store, out.RunID, domain.Succeeded, domain.Failed)
	if run.Status != domain.Succeeded {
		t.Fatalf("超时后应由模型收口，当前 %s/%s", run.Status, run.ErrorDetail)
	}
	evs, _ := store.ListEvents(context.Background(), out.RunID, 0)
	var timeoutResume bool
	for _, e := range evs {
		if e.Type == "run.resumed" {
			var d map[string]any
			_ = json.Unmarshal(e.Data, &d)
			if d["decision"] == "timeout" {
				timeoutResume = true
			}
		}
	}
	if !timeoutResume {
		t.Fatalf("应发出 decision=timeout 的 run.resumed: %d events", len(evs))
	}
}

// 审批权限的两条路：持 approval.decide（force=true）可批任何单；
// 否则只能批「自己发起的 run」（网站使用态的内联确认），别人的单一律 DENIED。
func TestResumeOnlyOwnRunWithoutApprovalRight(t *testing.T) {
	st := newFakeStore()
	dir := approvalDir(t)
	svc := New(st, dir, fakeLLM{}, nil, nil)

	// 构造一个属于 m-owner 的暂停 run（带 pending 审批）。
	run := &domain.Run{ID: "r1", TenantID: "t1", EmployeeID: "e1", Status: domain.Paused,
		Version: 1, Principal: []byte(`{"memberId":"m-owner"}`), Inputs: []byte(`{"text":"hi"}`)}
	st.runs["r1"] = run
	st.pending["r1"] = &domain.PendingApproval{ID: "p1", RunID: "r1", TaskID: "t1", Status: "pending",
		Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}

	// 别人（无审批权）→ DENIED
	out, err := svc.Resume(context.Background(), ResumeInput{
		RunID: "r1", TaskID: "t1", Decision: "approve", DecidedBy: "m-other",
	})
	if err != nil {
		t.Fatalf("resume err: %v", err)
	}
	if out.Result != "DENIED" {
		t.Fatalf("他人代批应 DENIED，得到 %s", out.Result)
	}

	// 有审批权（force）→ 放行到后续流程
	out, err = svc.Resume(context.Background(), ResumeInput{
		RunID: "r1", TaskID: "t1", Decision: "approve", DecidedBy: "m-other", Force: true,
	})
	if err != nil {
		t.Fatalf("resume err: %v", err)
	}
	if out.Result == "DENIED" {
		t.Fatal("持审批权不应被拦")
	}
}

// ---------- 长期用户记忆（fake） ----------

func (f *fakeStore) ListUserMemories(_ context.Context, tenantID, agentID, userID, _ string, limit int) ([]domain.UserMemory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.UserMemory
	for _, m := range f.memories {
		if m.TenantID == tenantID && m.AgentID == agentID && m.UserID == userID {
			out = append(out, m)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) ListAllUserMemories(_ context.Context, tenantID, userID string, limit int) ([]domain.UserMemory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.UserMemory
	for _, m := range f.memories {
		if m.TenantID == tenantID && m.UserID == userID {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeStore) AddUserMemory(_ context.Context, m *domain.UserMemory) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.memories = append(f.memories, *m)
	return nil
}

func (f *fakeStore) DeleteUserMemory(_ context.Context, tenantID, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, m := range f.memories {
		if m.ID == id && m.TenantID == tenantID && m.UserID == userID {
			f.memories = append(f.memories[:i], f.memories[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) ClearUserMemories(_ context.Context, tenantID, agentID, userID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := len(f.memories)
	var keep []domain.UserMemory
	for _, m := range f.memories {
		if m.TenantID == tenantID && m.AgentID == agentID && m.UserID == userID {
			continue
		}
		keep = append(keep, m)
	}
	f.memories = keep
	return int64(before - len(keep)), nil
}

// recordingLocker 记录每次租约的 key（用于断言 resume 也抢同一把会话锁）。
type recordingLocker struct {
	mu   sync.Mutex
	keys []string
}

func (l *recordingLocker) Acquire(_ context.Context, key string, _ time.Duration) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keys = append(l.keys, key)
	return func() {}, nil
}

func (l *recordingLocker) seen() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.keys...)
}

// 恢复（人工批准）必须复用 execute 的会话租约：否则恢复与同会话新消息并行写同一张卡片。
func TestResumeAcquiresConversationLease(t *testing.T) {
	store := newFakeStore()
	locker := &recordingLocker{}
	svc := newSvcWithLLM(t, store, approvalDir(t), approvalLLM())
	svc.ConvLock = locker

	out, err := svc.SubmitTurn(context.Background(), SubmitInput{
		TenantID: "t1", EmployeeID: "e1", IdempotencyKey: "k-lease", Text: "记住偏好",
		ConversationKey: "conv-lease", Source: "im", Principal: []byte(`{"memberId":"m1"}`),
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	waitStatus(t, store, out.RunID, domain.Paused)
	pendingList, _ := store.ListPending(context.Background(), "t1", "", "pending")
	if len(pendingList) != 1 {
		t.Fatalf("want 1 pending, got %d", len(pendingList))
	}
	res, err := svc.Resume(context.Background(), ResumeInput{
		RunID: out.RunID, TaskID: pendingList[0].TaskID, Decision: "approve",
		DecidedBy: "m1", Force: true,
	})
	if err != nil || res.Result != "RESUMED" {
		t.Fatalf("resume: %+v err=%v", res, err)
	}
	waitStatus(t, store, out.RunID, domain.Succeeded)

	want := "sb:lease:conv:conv-lease"
	var executeSeen, resumeSeen bool
	keys := locker.seen()
	if len(keys) < 2 {
		t.Fatalf("execute 与 resume 都应抢租约，实际 %v", keys)
	}
	for _, k := range keys {
		if k == want {
			if !executeSeen {
				executeSeen = true
			} else {
				resumeSeen = true
			}
		}
	}
	if !executeSeen || !resumeSeen {
		t.Fatalf("期望同一把会话锁被抢两次（execute + resume），实际 %v", keys)
	}
}

func (f *fakeStore) SetLinkedSpan(_ context.Context, runID, spanCtx string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.runs[runID]; ok {
		r.LinkedSpanCtx = spanCtx
	}
	return nil
}

// RecentRunsByWorkspace 复刻 pg 的「按 workspace + 成员 principal」查询。
func (f *fakeStore) RecentRunsByWorkspace(_ context.Context, tenantID, workspaceID, memberID string, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for id, r := range f.runs {
		if r.TenantID != tenantID || r.WorkspaceID != workspaceID {
			continue
		}
		if !strings.Contains(string(r.Principal), memberID) {
			continue
		}
		out = append(out, id)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}
