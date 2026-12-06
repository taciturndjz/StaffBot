package app

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"staffbot/services/control-plane/domain"
)

// 知识切片与向量检索（W3.1）：
//   同步/更新知识源 → 切片 → 向量化 → 落 cp.knowledge_chunk；
//   运行期 → 按提问向量 top-k（ACL 下推 SQL）→ 拼进 llm.system。
// 切片与向量都在保存时冻结，检索只读取快照，保证已发布版本可回放。

const (
	chunkMaxRunes = 800
	chunkOverlap  = 100
	defaultTopK   = 5
)

// embedder 返回当前向量化实现（未注入时用本地哈希向量，保证离线可跑）。
func (s *Service) embedder() domain.Embedder {
	if s.Embed != nil {
		return s.Embed
	}
	return domain.LocalEmbedder{}
}

// reindexKnowledge 重建某知识源的切片索引。失败返回错误（调用方决定是否把源标 error）。
func (s *Service) reindexKnowledge(ctx context.Context, p domain.Principal, src *domain.KnowledgeSource) (int, error) {
	chunks := domain.ChunkMarkdown(src.Markdown, chunkMaxRunes, chunkOverlap)
	if len(chunks) == 0 {
		if err := s.Store.ReplaceChunks(ctx, src.TenantID, src.ID, src.CreatedBy, "", nil, nil); err != nil {
			return 0, err
		}
		return 0, nil
	}
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		head := c.Heading
		if head != "" {
			head += "\n"
		}
		texts[i] = head + c.Text
	}
	emb := s.embedder()
	vecs, err := emb.Embed(ctx, texts)
	if err != nil {
		return 0, err
	}
	if len(vecs) != len(chunks) {
		return 0, fmt.Errorf("向量数量 %d 与切片 %d 不一致", len(vecs), len(chunks))
	}
	team := ""
	if m, err := s.Store.MemberByID(ctx, src.TenantID, src.CreatedBy); err == nil {
		team = m.TeamName
	}
	if err := s.Store.ReplaceChunks(ctx, src.TenantID, src.ID, src.CreatedBy, team, chunks, vecs); err != nil {
		return 0, err
	}
	return len(chunks), nil
}

// RetrievalStats 是检索的可观测结果（degraded 必须回传给调用方，不允许静默降级）。
type RetrievalStats struct {
	Candidates   int
	ACLFiltered  int
	RerankMS     int
	Degraded     bool
	DegradeCause string
}

// Reranker 是可选精排端口（未注入 = 不精排，不算降级）。
type Reranker interface {
	Rerank(ctx context.Context, query string, chunks []domain.RetrievedChunk) ([]domain.RetrievedChunk, error)
}

// SetReranker 由装配根注入（当前无外部 rerank provider，留端口 + fail-open 语义）。
func (s *Service) SetReranker(r Reranker) { s.Rerank = r }

// Retrieve 是检索用例：向量 top-40 + BM25 top-40 → RRF 融合 →（可选）rerank top-K。
// 三条硬约束：ACL 全程下推 SQL；rerank 超 800ms fail-open 并标 degraded；群聊走木桶交集。
func (s *Service) Retrieve(ctx context.Context, p domain.Principal, sourceIDs []string, query string, topK int) ([]domain.RetrievedChunk, RetrievalStats, error) {
	return s.RetrieveScoped(ctx, p, sourceIDs, query, topK, "p2p")
}

// RetrieveScoped 带会话类型：group 时收紧为「Caller ∩ Group Scope」，并把被排除的命中数报给上层。
func (s *Service) RetrieveScoped(ctx context.Context, p domain.Principal, sourceIDs []string, query string,
	topK int, chatType string) ([]domain.RetrievedChunk, RetrievalStats, error) {
	return s.RetrieveScopedGroup(ctx, p, sourceIDs, query, topK, chatType, "")
}

// RetrieveScopedGroup 是带「群绑定部门」的版本：groupTeam 非空时木桶按群的部门收紧。
func (s *Service) RetrieveScopedGroup(ctx context.Context, p domain.Principal, sourceIDs []string, query string,
	topK int, chatType, groupTeam string) ([]domain.RetrievedChunk, RetrievalStats, error) {
	var stats RetrievalStats
	if strings.TrimSpace(query) == "" || len(sourceIDs) == 0 {
		return nil, stats, nil
	}
	if topK <= 0 || topK > 20 {
		topK = defaultTopK
	}
	// 身份一律回源 DB：gRPC 调用方只带 member_id，角色/开关不传（防伪造，和 AuthzService.Check 一致）。
	allowedTeams := []string{}
	if p.MemberID != "" {
		m, err := s.Store.MemberByID(ctx, p.TenantID, p.MemberID)
		if err != nil {
			return nil, stats, ErrNotFound
		}
		p = principalOf(m)
		allowedTeams = s.visibleTeams(ctx, p.TenantID, m)
	}
	vecs, err := s.embedder().Embed(ctx, []string{query})
	if err != nil {
		return nil, stats, err
	}
	if len(vecs) != 1 {
		return nil, stats, fmt.Errorf("检索向量数量异常：%d", len(vecs))
	}
	govern := s.CanGovernAll(ctx, p) // 全租户知识可见只归企业管理员
	group := chatType == "group"
	const legs = 40
	vecHits, err := s.Store.SearchChunks(ctx, p.TenantID, p.MemberID, allowedTeams, govern, sourceIDs, vecs[0], legs, group, groupTeam)
	if err != nil {
		return nil, stats, err
	}
	stats.Candidates = len(vecHits)
	lexHits, lexErr := s.Store.SearchChunksBM25(ctx, p.TenantID, p.MemberID, allowedTeams, govern, sourceIDs, query, legs, group, groupTeam)
	if lexErr != nil {
		// 词法腿失败不影响主链路（向量仍可用），但必须标 degraded + WARN。
		stats.Degraded = true
		stats.DegradeCause = "bm25_unavailable"
		s.Log.Warn("bm25 leg failed (degraded)", "err", lexErr)
	}
	merged := RRF(vecHits, lexHits, 60)
	stats.Candidates = len(merged)
	if group {
		// 木桶原则的可观测面：群里看不到、但提问人本人能看到的命中数（>0 说明发生了受限资料拦截）。
		if own, err := s.Store.SearchChunks(ctx, p.TenantID, p.MemberID, allowedTeams, govern, sourceIDs, vecs[0], legs, false, ""); err == nil {
			seen := make(map[string]bool, len(merged))
			for _, c := range merged {
				seen[c.SourceID+"|"+c.Heading+"|"+c.Text] = true
			}
			for _, c := range own {
				if !seen[c.SourceID+"|"+c.Heading+"|"+c.Text] {
					stats.ACLFiltered++
				}
			}
		}
	}
	if s.Rerank != nil && len(merged) > topK {
		started := time.Now()
		rctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		reranked, rerr := s.Rerank.Rerank(rctx, query, merged)
		cancel()
		stats.RerankMS = int(time.Since(started).Milliseconds())
		if rerr != nil || len(reranked) == 0 {
			stats.Degraded = true
			stats.DegradeCause = "rerank_timeout_or_error"
			s.Log.Warn("rerank failed (fail-open)", "err", rerr, "ms", stats.RerankMS)
		} else {
			merged = reranked
		}
	}
	if len(merged) > topK {
		merged = merged[:topK]
	}
	// 检索结果只记数量与来源数，不记正文（正文可能含企业敏感内容）。
	s.Log.Info("knowledge retrieve", "member", p.MemberID, "sources", len(sourceIDs),
		"hits", len(merged), "group", group, "degraded", stats.Degraded)
	return merged, stats, nil
}

// RRF 是 Reciprocal Rank Fusion：两路名次融合，免去「向量分与 BM25 分不可比」的归一化问题。
// k=60 是业界常用阻尼（Cormack et al. 2009）；同分时保留向量腿的顺序（向量腿在前）。
func RRF(vecLeg, lexLeg []domain.RetrievedChunk, k float64) []domain.RetrievedChunk {
	if k <= 0 {
		k = 60
	}
	type scored struct {
		chunk domain.RetrievedChunk
		score float64
		order int
	}
	acc := map[string]*scored{}
	add := func(list []domain.RetrievedChunk) {
		for i, c := range list {
			key := c.SourceID + "|" + c.Heading + "|" + c.Text
			s, ok := acc[key]
			if !ok {
				s = &scored{chunk: c, order: len(acc)}
				acc[key] = s
			}
			s.score += 1 / (k + float64(i+1))
		}
	}
	add(vecLeg)
	add(lexLeg)
	out := make([]scored, 0, len(acc))
	for _, s := range acc {
		out = append(out, *s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score == out[j].score {
			return out[i].order < out[j].order
		}
		return out[i].score > out[j].score
	})
	res := make([]domain.RetrievedChunk, 0, len(out))
	for _, s := range out {
		c := s.chunk
		c.Score = s.score
		res = append(res, c)
	}
	return res
}

// SetEmbedder 由装配根注入远端向量化实现（未注入则用 domain.LocalEmbedder）。
func (s *Service) SetEmbedder(e domain.Embedder) { s.Embed = e }

// visibleTeams 是扁平团队的可见范围：只有成员自己的团队名（空则 nil）。
// ACL 仍在 SQL 里下推（私聊看本人+本团队，群聊仅看群绑定团队且排除 only_me）。
func (s *Service) visibleTeams(_ context.Context, _ string, m *domain.Member) []string {
	if m == nil || m.TeamName == "" {
		return nil
	}
	return []string{m.TeamName}
}
