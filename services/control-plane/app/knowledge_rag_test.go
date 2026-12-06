package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"staffbot/services/control-plane/domain"
)

// plainMember 建一个普通成员（member 角色 + 指定团队），权限走出厂默认。
func plainMember(t *testing.T, svc *Service, name, team, id string) domain.Principal {
	t.Helper()
	m := &domain.Member{ID: id, TenantID: svc.Tenant, Email: name + "@corp.dev", DisplayName: name,
		TeamName: team, Status: "active", PermEpoch: 1}
	if err := svc.Store.CreateMember(context.Background(), m, []string{domain.RoleMember}, "seed"); err != nil {
		t.Fatalf("create member %s: %v", name, err)
	}
	return domain.Principal{TenantID: svc.Tenant, MemberID: m.ID, Roles: []string{domain.RoleMember}}
}

func newRAGSvc(t *testing.T) (*Service, domain.Principal) {
	t.Helper()
	store := newMemStore()
	store.rolePerms[domain.RoleMember] = []string{domain.PermEmployeeUse, domain.PermEmployeeCreate, domain.PermEmployeeEdit, domain.PermRunViewOwn}
	svc := New(store, nil, nil, "00000000-0000-0000-0000-000000000001", nil)
	svc.Authz = &Authz{Store: store}
	owner := plainMember(t, svc, "测试成员", "研发一组", "01930000-0000-7000-8000-000000000013")
	svc.SetDocFetcher(fakeDocs{content: "## 住宿\n\n一线城市 550 元/晚。"})
	return svc, owner
}

// 检索必须按 ACL 过滤：本人与同团队命中，跨团队一条都拿不到（ACL 下推 SQL）。
func TestRetrieveAppliesACL(t *testing.T) {
	ctx := context.Background()
	svc, owner := newRAGSvc(t)
	src, err := svc.CreateKnowledgeSource(ctx, owner, "https://x.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	if src.Chunks == 0 {
		t.Fatal("同步成功必须产生切片")
	}

	if got, _, err := svc.Retrieve(ctx, owner, []string{src.ID}, "住宿标准 多少钱", 5); err != nil || len(got) == 0 {
		t.Fatalf("本人应检索到资料: err=%v n=%d", err, len(got))
	}
	peer := plainMember(t, svc, "测试组长", "研发一组", "01930000-0000-7000-8000-000000000011")
	if got, _, _ := svc.Retrieve(ctx, peer, []string{src.ID}, "住宿标准", 5); len(got) == 0 {
		t.Fatal("同团队成员应能检索到")
	}
	outsider := plainMember(t, svc, "李四", "算法与评测组", "01930000-0000-7000-8000-0000000000a9")
	if got, _, _ := svc.Retrieve(ctx, outsider, []string{src.ID}, "住宿标准", 5); len(got) != 0 {
		t.Fatalf("跨团队不得检索到任何切片，得到 %d 条", len(got))
	}
	// 无团队的人也不得因为「团队都是空串」而误命中。
	lonely := plainMember(t, svc, "王五", "", "01930000-0000-7000-8000-0000000000a8")
	if got, _, _ := svc.Retrieve(ctx, lonely, []string{src.ID}, "住宿标准", 5); len(got) != 0 {
		t.Fatalf("无团队成员不得靠空团队命中，得到 %d 条", len(got))
	}
}

// knowledgeScope 的可见性判定（列表/挂载/重建共用的唯一入口）。
func TestKnowledgeScopeVisibility(t *testing.T) {
	ctx := context.Background()
	svc, owner := newRAGSvc(t)
	svc.SetDocFetcher(fakeDocs{content: "正文。"})
	src, err := svc.CreateKnowledgeSource(ctx, owner, "https://x.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	peer := plainMember(t, svc, "测试组长", "研发一组", "01930000-0000-7000-8000-000000000011")
	outsider := plainMember(t, svc, "李四", "算法与评测组", "01930000-0000-7000-8000-0000000000a9")
	lonely := plainMember(t, svc, "王五", "", "01930000-0000-7000-8000-0000000000a8")

	if len(svc.knowledgeScope(ctx, owner).teams) == 0 {
		t.Fatal("scope 应一次取到成员表")
	}
	for name, tc := range map[string]struct {
		p    domain.Principal
		want bool
	}{
		"本人":  {owner, true},
		"同团队": {peer, true},
		"跨团队": {outsider, false},
		"无团队": {lonely, false},
	} {
		if got := svc.knowledgeScope(ctx, tc.p).canSee(src.CreatedBy); got != tc.want {
			t.Fatalf("%s 可见性期望 %v，得到 %v", name, tc.want, got)
		}
	}
	// 列表接口与 scope 判定必须一致（不能一个能看一个不能）。
	list, err := svc.ListKnowledgeSources(ctx, peer)
	if err != nil || len(list) != 1 {
		t.Fatalf("同团队应看到 1 篇，得到 %d (%v)", len(list), err)
	}
	if list, _ := svc.ListKnowledgeSources(ctx, outsider); len(list) != 0 {
		t.Fatalf("跨团队应看到 0 篇，得到 %d", len(list))
	}
}

// 他人不可见的资料不得被挂到自己的 Agent 上（否则等于读正文）。
func TestExpandKnowledgeRejectsOtherTeamSource(t *testing.T) {
	ctx := context.Background()
	svc, owner := newRAGSvc(t)
	src, err := svc.CreateKnowledgeSource(ctx, owner, "https://x.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	outsider := plainMember(t, svc, "李四", "算法与评测组", "01930000-0000-7000-8000-0000000000a9")
	specRaw, _ := json.Marshal(map[string]any{
		"identity":  map[string]any{"display_name": "蹭资料的 Agent", "soul_md": "x"},
		"model":     map[string]any{"route": "route:default-chat"},
		"knowledge": map[string]any{"source_ids": []string{src.ID}, "top_k": 5},
	})
	_, err = svc.CreateEmployee(ctx, outsider, BasicInput{Spec: specRaw})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨团队挂载应 404，得到 %v", err)
	}
}

// failingEmbedder 模拟 embedding 服务不可用。
type failingEmbedder struct{}

func (failingEmbedder) Dim() int { return 384 }
func (failingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("embed: upstream 503")
}

// 重建索引失败（hard=false）不得把源标 error、也不得清掉旧切片——旧正文与旧切片仍然一致。
// 而首次/重新同步失败（hard=true）必须标 error，否则会出现「源正常但检索不到」。
func TestReindexFailureKeepsSourceUsable(t *testing.T) {
	ctx := context.Background()
	svc, owner := newRAGSvc(t)
	src, err := svc.CreateKnowledgeSource(ctx, owner, "https://x.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	if n, _ := svc.Store.CountChunks(ctx, src.TenantID, src.ID); n == 0 {
		t.Fatal("初始应有切片")
	}

	svc.SetEmbedder(failingEmbedder{})
	if _, err := svc.ReindexKnowledgeSource(ctx, owner, src.ID); err == nil {
		t.Fatal("embedding 失败应返回错误")
	}
	got, _ := svc.Store.GetKnowledgeSource(ctx, src.TenantID, src.ID)
	if got.Status != "ok" {
		t.Fatalf("重建失败不应把源标 error（否则 Agent 静默失去资料）: status=%s err=%s", got.Status, got.Error)
	}
	if n, _ := svc.Store.CountChunks(ctx, src.TenantID, src.ID); n == 0 {
		t.Fatal("重建失败不应清空旧切片（ReplaceChunks 是事务，应回滚）")
	}
	// 恢复 embedding 后旧切片仍可检索（证明回滚保住的是可用数据，不是空表）。
	svc.SetEmbedder(nil)
	if chunks, _, err := svc.Retrieve(ctx, owner, []string{src.ID}, "住宿", 5); err != nil || len(chunks) == 0 {
		t.Fatalf("旧切片应仍可检索: n=%d err=%v", len(chunks), err)
	}

	// 重新同步（hard=true）失败则必须标 error。
	svc.SetDocFetcher(fakeDocs{content: "## 新正文\n\n换了内容。"})
	svc.SetEmbedder(failingEmbedder{})
	if _, err := svc.SyncKnowledgeSource(ctx, owner, src.ID); err == nil {
		t.Fatal("同步 + embedding 失败应返回错误")
	}
	got, _ = svc.Store.GetKnowledgeSource(ctx, src.TenantID, src.ID)
	if got.Status != "error" {
		t.Fatalf("正文已变但索引失败，源必须标 error: status=%s", got.Status)
	}
}

// ---------- W3.3 混合检索 ----------

// RRF 融合：只被词法腿命中的切片也必须进结果；两腿都命中的排最前。
func TestRRFFusesBothLegs(t *testing.T) {
	vec := []domain.RetrievedChunk{
		{SourceID: "s1", Heading: "h1", Text: "向量第一", Score: 0.9},
		{SourceID: "s1", Heading: "h2", Text: "向量第二", Score: 0.8},
	}
	lex := []domain.RetrievedChunk{
		{SourceID: "s1", Heading: "h2", Text: "向量第二", Score: 3},
		{SourceID: "s1", Heading: "h9", Text: "只有词法命中", Score: 2},
	}
	out := RRF(vec, lex, 60)
	if len(out) != 3 {
		t.Fatalf("应融合成 3 条（去重后），实际 %d", len(out))
	}
	if out[0].Text != "向量第二" {
		t.Fatalf("两腿都命中的应排第一，实际 %q", out[0].Text)
	}
	found := false
	for _, c := range out {
		if c.Text == "只有词法命中" {
			found = true
		}
	}
	if !found {
		t.Fatal("仅词法命中的切片不能丢")
	}
	// 分数必须单调递减。
	for i := 1; i < len(out); i++ {
		if out[i].Score > out[i-1].Score {
			t.Fatalf("分数未按降序: %+v", out)
		}
	}
	if got := RRF(nil, nil, 60); len(got) != 0 {
		t.Fatalf("空输入应返回空: %+v", got)
	}
}

// 群聊木桶原则：只有团队共享的资料能进群上下文，个人 only_me 文档被排除且计数上报。
func TestRetrieveGroupScopeBucket(t *testing.T) {
	ctx := context.Background()
	svc, owner := newRAGSvc(t)
	src, err := svc.CreateKnowledgeSource(ctx, owner, "https://x.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	// 私聊口径：本人能检索到（created_by=本人）。
	if got, _, err := svc.RetrieveScoped(ctx, owner, []string{src.ID}, "住宿标准", 5, "p2p"); err != nil || len(got) == 0 {
		t.Fatalf("私聊应命中: n=%d err=%v", len(got), err)
	}
	// 群聊口径：本人（同团队）团队共享仍然可见。
	if got, _, err := svc.RetrieveScoped(ctx, owner, []string{src.ID}, "住宿标准", 5, "group"); err != nil || len(got) == 0 {
		t.Fatalf("同团队共享资料应能进群: n=%d err=%v", len(got), err)
	}
	// 无团队成员的私聊专属资料：群聊里绝不出现，且 ACLFiltered > 0（触发转私聊）。
	lonely := plainMember(t, svc, "独行侠", "", "01930000-0000-7000-8000-0000000000b1")
	svc.SetDocFetcher(fakeDocs{content: "## 私密\n\n只有我能看的处置手册。"})
	priv, err := svc.CreateKnowledgeSource(ctx, lonely, "https://x.feishu.cn/docx/priv")
	if err != nil {
		t.Fatalf("create private source: %v", err)
	}
	got, stats, err := svc.RetrieveScoped(ctx, lonely, []string{priv.ID}, "处置手册", 5, "p2p")
	if err != nil || len(got) == 0 {
		t.Fatalf("本人在私聊应能命中自己的资料: n=%d err=%v", len(got), err)
	}
	gotGroup, statsGroup, err := svc.RetrieveScoped(ctx, lonely, []string{priv.ID}, "处置手册", 5, "group")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotGroup) != 0 {
		t.Fatalf("群聊绝不能拿到 only_me 资料: %+v", gotGroup)
	}
	if statsGroup.ACLFiltered == 0 {
		t.Fatalf("必须上报被拦下的命中数（否则无法触发转私聊）: %+v", statsGroup)
	}
	_ = stats
}

// rerank 超时/失败 → fail-open 返回 RRF 结果并标 degraded=true（禁止静默降级）。
func TestRetrieveRerankFailOpen(t *testing.T) {
	ctx := context.Background()
	svc, owner := newRAGSvc(t)
	// 多片段源：候选数 > top_k 才会触发精排。
	svc.SetDocFetcher(fakeDocs{content: "## 住宿\n\n一线城市 550 元/晚。\n\n## 交通\n\n高铁二等座实报实销。\n\n## 餐补\n\n每人每日 100 元。"})
	src, err := svc.CreateKnowledgeSource(ctx, owner, "https://x.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	if src.Chunks < 2 {
		t.Fatalf("夹具需要多片段源，实际 %d", src.Chunks)
	}
	svc.SetReranker(slowReranker{})
	got, stats, err := svc.Retrieve(ctx, owner, []string{src.ID}, "住宿标准", 1)
	if err != nil {
		t.Fatalf("rerank 失败不得让检索失败: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("fail-open 必须返回 RRF 结果")
	}
	if !stats.Degraded || stats.DegradeCause != "rerank_timeout_or_error" {
		t.Fatalf("必须标 degraded 且给出原因: %+v", stats)
	}
	// 正常 rerank：按精排顺序返回，不标降级。
	svc.SetReranker(reverseReranker{})
	got, stats, err = svc.Retrieve(ctx, owner, []string{src.ID}, "住宿标准", 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("rerank 正常时返回 top-k: n=%d err=%v", len(got), err)
	}
	if stats.Degraded {
		t.Fatalf("rerank 成功不应标降级: %+v", stats)
	}
}

type slowReranker struct{}

func (slowReranker) Rerank(ctx context.Context, _ string, _ []domain.RetrievedChunk) ([]domain.RetrievedChunk, error) {
	<-ctx.Done() // 模拟超时（800ms 上限由 Retrieve 承担）
	return nil, ctx.Err()
}

type reverseReranker struct{}

func (reverseReranker) Rerank(_ context.Context, _ string, chunks []domain.RetrievedChunk) ([]domain.RetrievedChunk, error) {
	out := append([]domain.RetrievedChunk{}, chunks...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// 群↔部门绑定是木桶原则的「群的部门」这一维。没有它时，A 部门成员在 B 部门的群提问
// 会把 A 部门共享文档直接发进 B 的群 —— 这是越权，不是「简化」。
func TestGroupDeptBindingEnforcesBarrelIntersection(t *testing.T) {
	ctx := context.Background()
	svc, owner := newRAGSvc(t)
	// owner 属于团队 A，创建一篇「团队 A 共享」的文档。
	ownTeam := teamOfMember(svc.Store.(*memStore), owner.MemberID)
	if ownTeam == "" {
		t.Fatalf("夹具需要 owner 有团队，实际为空")
	}
	src, err := svc.CreateKnowledgeSource(ctx, owner, "https://x.feishu.cn/docx/teamA")
	if err != nil {
		t.Fatal(err)
	}

	// 1) 群绑定**别的**部门 B：A 成员在 B 的群里检索 → 交集为空 → 零命中。
	got, stats, err := svc.RetrieveScopedGroup(ctx, owner, []string{src.ID}, "住宿标准", 5, "group", "团队B-不存在")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("跨部门群不得拿到 A 团队资料，实际命中 %d 条: %+v", len(got), got)
	}
	_ = stats

	// 2) 群绑定**本**部门 A：同部门群 → 命中（与升级前行为一致）。
	got, _, err = svc.RetrieveScopedGroup(ctx, owner, []string{src.ID}, "住宿标准", 5, "group", ownTeam)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("同部门群应能命中团队共享资料")
	}

	// 3) 群未绑定（groupTeam=""）→ 回退提问人团队，命中（向后兼容）。
	got, _, err = svc.RetrieveScopedGroup(ctx, owner, []string{src.ID}, "住宿标准", 5, "group", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("未绑定群应回退到提问人团队")
	}

	// 4) 私聊不受群绑定影响（groupTeam 只在群聊生效）。
	got, _, err = svc.RetrieveScopedGroup(ctx, owner, []string{src.ID}, "住宿标准", 5, "p2p", "团队B-不存在")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("私聊不该被群绑定影响")
	}
}
