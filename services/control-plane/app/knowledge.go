package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// SetDocFetcher 由装配根注入（未注入时知识源接口一律 fail-closed）。
func (s *Service) SetDocFetcher(f ports.DocFetcher) { s.Docs = f }

// ListKnowledgeSources 返回「我能看到」的知识源（不含正文）：
// 我同步的、同团队的，或持有全局巡检开关的管理员看全部。
func (s *Service) ListKnowledgeSources(ctx context.Context, p domain.Principal) ([]domain.KnowledgeSource, error) {
	all, err := s.Store.ListKnowledgeSources(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	sc := s.knowledgeScope(ctx, p)
	out := make([]domain.KnowledgeSource, 0, len(all))
	for _, k := range all {
		if sc.canSee(k.CreatedBy) {
			out = append(out, k)
		}
	}
	return out, nil
}

// knowledgeScope 把「谁能看哪份资料」的判定材料一次性取好：一次 ListMembers，
// 避免按知识源逐条查成员（200 源 = 400 次查询的 N+1）。
// 团队取成员的 team_name（已含「继承直属管理员团队」的 COALESCE），与切片表写入时一致。
type knowledgeScope struct {
	govern bool
	me     string
	team   string
	teams  map[string]string // memberID → team
}

func (s *Service) knowledgeScope(ctx context.Context, p domain.Principal) knowledgeScope {
	sc := knowledgeScope{govern: s.CanGovernAll(ctx, p), me: p.MemberID}
	if p.MemberID == "" {
		return sc
	}
	// 只要 id → team 一列：为了一次团队名查询去拉整行成员是纯浪费（成员过千时每次检索都贵）。
	teams, err := s.Store.MemberTeamMap(ctx, p.TenantID)
	if err != nil {
		return sc
	}
	sc.teams = teams
	sc.team = sc.teams[p.MemberID]
	return sc
}

// canSee 是知识源可见性的唯一判定：本人 / 同团队 / 全局治理（企业管理员恒命中第一支）。
func (sc knowledgeScope) canSee(createdBy string) bool {
	if sc.govern || (createdBy != "" && createdBy == sc.me) {
		return true
	}
	if createdBy == "" || sc.team == "" {
		return false
	}
	t := sc.teams[createdBy]
	return t != "" && t == sc.team
}

// CreateKnowledgeSource 立即同步一篇飞书文档。失败时源落 error 状态并返回可读错误码。
func (s *Service) CreateKnowledgeSource(ctx context.Context, p domain.Principal, link string) (*domain.KnowledgeSource, error) {
	if err := s.canManageKnowledge(ctx, p); err != nil {
		return nil, err
	}
	if s.Docs == nil {
		return nil, Err(422, "SB-CP-1011", "管理员尚未配置飞书应用凭证，暂时只能粘贴正文")
	}
	kind, target, err := domain.ParseFeishuLink(link)
	if err != nil {
		return nil, Err(422, "SB-CP-1012", "只支持飞书 /docx/ 或 /wiki/ 链接")
	}
	src := &domain.KnowledgeSource{
		ID: idgen.New(), TenantID: p.TenantID, Provider: "feishu", Target: target,
		Kind: kind, Status: "ok", CreatedBy: p.MemberID,
	}
	if prev, perr := s.Store.KnowledgeSourceByTarget(ctx, p.TenantID, "feishu", target); perr == nil {
		src.ID = prev.ID
	}
	fillErr := s.fill(ctx, src, link)
	if err := s.Store.UpsertKnowledgeSource(ctx, src); err != nil {
		return nil, err
	}
	if fillErr != nil {
		return nil, fillErr
	}
	if err := s.indexOrFail(ctx, p, src, true); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "knowledge.source.create", "knowledge_source", src.ID, "allow",
		map[string]any{"provider": "feishu", "target": src.Target, "chars": src.Chars, "chunks": src.Chunks})
	return src, nil
}

// indexOrFail 建切片索引。
// hard=true（首次同步/重新同步：正文刚变）失败要把源标 error——否则「源看着正常但检索不到 / 检索到旧正文」；
// hard=false（重建索引：正文没变，旧切片仍有效）只报错不改状态，事务回滚后旧切片继续服务。
func (s *Service) indexOrFail(ctx context.Context, p domain.Principal, src *domain.KnowledgeSource, hard bool) error {
	n, err := s.reindexKnowledge(ctx, p, src)
	if err != nil {
		if hard {
			src.Status, src.Error = "error", "切片索引失败："+err.Error()
			_ = s.Store.UpsertKnowledgeSource(ctx, src)
		}
		return Err(422, "SB-CP-1016", "切片向量化失败："+err.Error())
	}
	src.Chunks = n
	return s.Store.UpsertKnowledgeSource(ctx, src)
}

// SyncKnowledgeSource 重新拉取正文（内容更新后手动触发）。
func (s *Service) SyncKnowledgeSource(ctx context.Context, p domain.Principal, id string) (*domain.KnowledgeSource, error) {
	if err := s.canManageKnowledge(ctx, p); err != nil {
		return nil, err
	}
	src, err := s.Store.GetKnowledgeSource(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	link := src.Target
	if src.Kind == "wiki" {
		link = "https://feishu.cn/wiki/" + src.Target
	} else {
		link = "https://feishu.cn/docx/" + src.Target
	}
	fillErr := s.fill(ctx, src, link)
	if err := s.Store.UpsertKnowledgeSource(ctx, src); err != nil {
		return nil, err
	}
	if fillErr != nil {
		return nil, fillErr
	}
	if err := s.indexOrFail(ctx, p, src, true); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "knowledge.source.sync", "knowledge_source", src.ID, "allow",
		map[string]any{"target": src.Target, "chars": src.Chars, "chunks": src.Chunks})
	return src, nil
}

// ReindexKnowledgeSource 用库里的正文快照重建切片索引（升级/换 embedding 模型后用，不重新拉飞书）。
func (s *Service) ReindexKnowledgeSource(ctx context.Context, p domain.Principal, id string) (*domain.KnowledgeSource, error) {
	src, err := s.Store.GetKnowledgeSource(ctx, p.TenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	if !s.knowledgeScope(ctx, p).canSee(src.CreatedBy) {
		return nil, ErrNotFound
	}
	if src.Status != "ok" || strings.TrimSpace(src.Markdown) == "" {
		return nil, Err(422, "SB-CP-1014", "该知识源没有可用的正文快照，请先同步")
	}
	// 重建失败不把源标 error：ReplaceChunks 是事务，旧切片与正文仍一致，检索照常可用。
	if err := s.indexOrFail(ctx, p, src, false); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "knowledge.source.reindex", "knowledge_source", id, "allow",
		map[string]any{"chunks": src.Chunks})
	return src, nil
}

// DeleteKnowledgeSource 删除源；引用它的 Agent 保留已保存的快照。
func (s *Service) DeleteKnowledgeSource(ctx context.Context, p domain.Principal, id string) error {
	if err := s.canManageKnowledge(ctx, p); err != nil {
		return err
	}
	if err := s.Store.DeleteKnowledgeSource(ctx, p.TenantID, id); err != nil {
		return ErrNotFound
	}
	s.audit(ctx, p, "knowledge.source.delete", "knowledge_source", id, "allow", nil)
	return nil
}

// canManageKnowledge 复用「创建 Agent」权限：能创建 Agent 才能挂知识源。
// 不传 approvalKind —— 知识源是自助动作，无权限直接 403，不生成审批单。
func (s *Service) canManageKnowledge(ctx context.Context, p domain.Principal) error {
	return s.gate(ctx, p, domain.PermEmployeeCreate, "", "", "", "")
}

// fill 拉正文并写入快照；错误映射成稳定的业务码，便于前端区分「没凭证 / 没权限 / 稍后重试」。
func (s *Service) fill(ctx context.Context, src *domain.KnowledgeSource, link string) error {
	doc, err := s.Docs.Fetch(ctx, link)
	if err != nil {
		src.Status, src.Error = "error", err.Error()
		switch {
		case errors.Is(err, ports.ErrDocNoCredentials):
			return Err(422, "SB-CP-1011", "管理员尚未配置飞书应用凭证，暂时只能粘贴正文")
		case errors.Is(err, ports.ErrDocForbidden):
			return Err(422, "SB-CP-1013", "飞书拒绝读取该文档：应用未开通此文档权限")
		}
		return Err(422, "SB-CP-1014", "同步失败："+err.Error())
	}
	src.Markdown = doc.Content
	src.Chars = len([]rune(strings.TrimSpace(doc.Content)))
	src.Revision = doc.Revision
	src.Title = doc.Title
	if src.Title == "" {
		src.Title = "飞书文档 " + src.Target[:min(8, len(src.Target))]
	}
	src.Status, src.Error = "ok", ""
	if src.Chars == 0 {
		src.Status, src.Error = "error", "文档正文为空（可能是空文档或纯附件）"
		return Err(422, "SB-CP-1014", "该文档正文为空，无法作为知识库资料")
	}
	return nil
}

// checkKnowledgeSources 校验 AgentSpec 声明的知识源存在且可见（不可见一律 404，不泄露存在性）。
// 正文永远不进 AgentSpec：运行时按 id 检索，ACL 在 SQL 里下推。
func (s *Service) checkKnowledgeSources(ctx context.Context, p domain.Principal, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	sc := s.knowledgeScope(ctx, p)
	for i, id := range ids {
		src, err := s.Store.GetKnowledgeSource(ctx, p.TenantID, id)
		if err != nil {
			return Err(422, "SB-CP-1015", fmt.Sprintf("知识源 %d 已被删除，请重新添加", i+1))
		}
		if !sc.canSee(src.CreatedBy) {
			return ErrNotFound
		}
		if src.Status != "ok" || strings.TrimSpace(src.Markdown) == "" {
			return Err(422, "SB-CP-1014", fmt.Sprintf("知识源「%s」同步失败，请先重新同步", src.Title))
		}
	}
	return nil
}

// BatchResult 是批量接入的结果：逐条成功/失败，不因单篇失败而丢掉其它文档。
type BatchResult struct {
	Items  []domain.KnowledgeSource `json:"items"`
	Failed []BatchFailure           `json:"failed"`
}

// BatchFailure 保留失败的链接与原因（前端逐条回显，便于用户单独重试）。
type BatchFailure struct {
	URL     string `json:"url"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// CreateTextKnowledgeSource 把手动正文（.md/.txt/粘贴）建成一个知识源：
// 走与飞书源完全相同的切片 + 向量 + ACL 链路，因此 Agent 只需挂 source_ids，
// 不再有「把正文塞进 DSL」那种脱离 ACL、改一次要重发版的旧做法。
func (s *Service) CreateTextKnowledgeSource(ctx context.Context, p domain.Principal, title, markdown string) (*domain.KnowledgeSource, error) {
	if err := s.canManageKnowledge(ctx, p); err != nil {
		return nil, err
	}
	md := strings.TrimSpace(markdown)
	if md == "" {
		return nil, Err(422, "SB-CP-1017", "资料正文不能为空")
	}
	if n := len([]rune(md)); n > 200000 {
		return nil, Err(422, "SB-CP-1017", "单个知识源正文不能超过 20 万字，请拆分")
	}
	if strings.TrimSpace(title) == "" {
		title = "手动资料"
	}
	src := &domain.KnowledgeSource{
		ID: idgen.New(), TenantID: p.TenantID, Provider: "manual", Target: "manual:" + idgen.New(),
		Kind: "text", Title: strings.TrimSpace(title), Markdown: md, Chars: len([]rune(md)),
		Status: "ok", CreatedBy: p.MemberID,
	}
	if err := s.Store.UpsertKnowledgeSource(ctx, src); err != nil {
		return nil, err
	}
	if err := s.indexOrFail(ctx, p, src, true); err != nil {
		return nil, err
	}
	s.audit(ctx, p, "knowledge.source.create", "knowledge_source", src.ID, "allow",
		map[string]any{"provider": "manual", "chars": src.Chars, "chunks": src.Chunks})
	return src, nil
}

// CreateKnowledgeSources 批量接入：上限 20 篇，逐条同步。
// 语义：能成功的都成功，失败的逐条返回原因（含未配置凭证时全部失败）。
func (s *Service) CreateKnowledgeSources(ctx context.Context, p domain.Principal, links []string) (*BatchResult, error) {
	if err := s.canManageKnowledge(ctx, p); err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, Err(422, "SB-CP-1012", "请至少提供一个飞书文档链接")
	}
	if len(links) > 20 {
		return nil, Err(422, "SB-CP-1012", "一次最多批量接入 20 篇文档")
	}
	out := &BatchResult{Items: []domain.KnowledgeSource{}, Failed: []BatchFailure{}}
	for _, link := range links {
		src, err := s.CreateKnowledgeSource(ctx, p, link)
		if err != nil {
			var ae *AppError
			if errors.As(err, &ae) {
				out.Failed = append(out.Failed, BatchFailure{URL: link, Code: ae.Code, Message: ae.Message})
			} else {
				out.Failed = append(out.Failed, BatchFailure{URL: link, Code: "SB-INTERNAL-0001", Message: "同步失败"})
			}
			continue
		}
		out.Items = append(out.Items, *src)
	}
	return out, nil
}
