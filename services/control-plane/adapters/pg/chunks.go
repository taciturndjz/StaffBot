package pg

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/domain"
)

// ReplaceChunks 在同一事务里整源重建切片（先删后插）：
// 同步/重新同步都是幂等的，失败时旧切片保留（事务回滚）。
func (s *Store) ReplaceChunks(ctx context.Context, tenantID, sourceID, createdBy, teamName string, chunks []domain.Chunk, vecs [][]float32) error {
	if len(chunks) != len(vecs) {
		return fmt.Errorf("chunks(%d) 与向量(%d) 数量不一致", len(chunks), len(vecs))
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM cp.knowledge_chunk WHERE tenant_id=$1 AND source_id=$2`, tenantID, sourceID); err != nil {
		return err
	}
	for i, c := range chunks {
		// 向量以 pgvector 的字面量 '[0.1,0.2]' 写入，避免驱动层再引一个类型依赖。
		if _, err := tx.Exec(ctx, `INSERT INTO cp.knowledge_chunk
(id,tenant_id,source_id,ord,heading,text,embedding,created_by,team_name)
VALUES ($1,$2,$3,$4,$5,$6,$7::vector,NULLIF($8,'')::uuid,$9)`,
			idgen.New(), tenantID, sourceID, c.Ord, c.Heading, c.Text, vectorLiteral(vecs[i]), createdBy, teamName); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE cp.knowledge_source SET chunks=$3 WHERE tenant_id=$1 AND id=$2`,
		tenantID, sourceID, len(chunks)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// chunkACL 是「谁能看哪条切片」的唯一 SQL 片段（两种检索腿共用，避免语义漂移）：
//   - 全局巡检（canGovern）不过滤；
//   - 私聊：本人创建的 or 同团队的；
//   - 群聊（groupScope）：只认团队共享（created_by 分支被强制去掉，个人 only_me 文档不进群上下文），
//     即「Caller 权限 ∩ 群安全范围」的木桶交集。
//
// $8 是 groupScope：true 时额外要求「必须团队共享」，即把 created_by 分支整体关掉。
// 参数必须始终出现（PG 无法推断未使用参数的␣类型，$3/$5 会被报 42P18）。
// chunkACL 是知识切片的唯一鉴权 SQL（ACL 全程下推，禁「取回再过滤」）。
//
// 参数：$3=memberID $4=可见部门名数组 $5=canGovern $8=groupScope $9=群的部门（空=不限）。
//
// **$4 是数组而不是单值**：部门负责人对子孙部门是单向可见（父查子），普通成员只有自己那一条
// （扁平团队 = 本人团队一个元素）。把「可见范围」算成一个集合传进来，SQL 就不需要知道团队模型。
//
// **群聊必须同时要求 c.team_name <> ”**：无团队的 only_me 文档与「群未绑定部门」的
// 空串会互相匹配（$9=” = c.team_name=”），实测把个人私密笔记发进了群 —— 这不是简化，
// 是越权。没有团队的群只能看到自己团队共享的（$9 为空则一条团队文档都不该给）。
//
// **群聊条件必须是 $9（群的部门）而不是 $4 里的任何一项**：群的公司边界是群的部门，
// 不是提问人的可见范围。若拿 $4 当群条件，「A 部门成员在 B 部门的群提问」就会把 A/B
// 部门共享文档直接发进群，负责人一问还会把子部门文档发进群 —— 越权，不是简化。
// 群未绑定部门时调用方传 $9 = 提问人团队（回退），行为与升级前一致。
//
// **only_me（team_name=”) 永远不会命中 ANY($4)**：`c.team_name <> ”` 把它挡在外面，
// 上级负责人也看不到下属的个人私密文档。
func chunkACL() string {
	return ` AND ($5::bool
       OR ($3::uuid IS NOT NULL AND c.created_by = $3::uuid)
       OR (c.team_name <> '' AND c.team_name = ANY($4::text[])))
  AND ($8::bool = false OR (c.team_name <> '' AND c.team_name = $9))`
}

// SearchChunks 是向量腿：按余弦距离取 topK，ACL **下推到 SQL**（禁「取回再过滤」）。
func (s *Store) SearchChunks(ctx context.Context, tenantID, memberID string, allowedTeams []string, canGovern bool,
	sourceIDs []string, vec []float32, topK int, groupScope bool, groupTeam string) ([]domain.RetrievedChunk, error) {
	if len(sourceIDs) == 0 || len(vec) == 0 {
		return nil, nil
	}
	if topK <= 0 {
		topK = 5
	}
	rows, err := s.Pool.Query(ctx, `
SELECT c.source_id::text, s.title, c.heading, c.text,
       (1 - (c.embedding <=> $6::vector))::float8 AS score
FROM cp.knowledge_chunk c
JOIN cp.knowledge_source s ON s.id = c.source_id AND s.tenant_id = c.tenant_id
WHERE c.tenant_id = $1
  AND c.source_id = ANY($2::uuid[])
  AND s.status = 'ok'`+chunkACL()+`
ORDER BY c.embedding <=> $6::vector
LIMIT $7`,
		tenantID, sourceIDs, emptyToNil(memberID), allowedTeams, canGovern, vectorLiteral(vec), topK, groupScope,
		resolveGroupTeam(groupScope, groupTeam, callerTeamOf(allowedTeams)))
	return scanChunks(rows, err)
}

// SearchChunksBM25 是词法腿：ts_rank 排序取 topK。中文分词能力有限（simple 配置按非字母切），
// 因此 BM25 只作为补充信号参与 RRF，不单独决定命中（ponytail：接入真正的 zhparser 后再调权重）。
func (s *Store) SearchChunksBM25(ctx context.Context, tenantID, memberID string, allowedTeams []string, canGovern bool,
	sourceIDs []string, query string, topK int, groupScope bool, groupTeam string) ([]domain.RetrievedChunk, error) {
	if len(sourceIDs) == 0 || strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if topK <= 0 {
		topK = 40
	}
	rows, err := s.Pool.Query(ctx, `
SELECT c.source_id::text, s.title, c.heading, c.text,
       ts_rank(c.content_tsv, plainto_tsquery('simple', $6))::float8 AS score
FROM cp.knowledge_chunk c
JOIN cp.knowledge_source s ON s.id = c.source_id AND s.tenant_id = c.tenant_id
WHERE c.tenant_id = $1
  AND c.source_id = ANY($2::uuid[])
  AND s.status = 'ok'
  AND c.content_tsv @@ plainto_tsquery('simple', $6)`+chunkACL()+`
ORDER BY score DESC
LIMIT $7`,
		tenantID, sourceIDs, emptyToNil(memberID), allowedTeams, canGovern, query, topK, groupScope,
		resolveGroupTeam(groupScope, groupTeam, callerTeamOf(allowedTeams)))
	return scanChunks(rows, err)
}

func scanChunks(rows pgx.Rows, err error) ([]domain.RetrievedChunk, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.RetrievedChunk
	for rows.Next() {
		var c domain.RetrievedChunk
		if err := rows.Scan(&c.SourceID, &c.Title, &c.Heading, &c.Text, &c.Score); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountChunks 返回某源当前切片数（重建后自检 / 排障用）。
func (s *Store) CountChunks(ctx context.Context, tenantID, sourceID string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM cp.knowledge_chunk WHERE tenant_id=$1 AND source_id=$2`,
		tenantID, sourceID).Scan(&n)
	return n, err
}

// vectorLiteral 把 float32 切片转成 pgvector 文本字面量（'[a,b,c]'）。
func vectorLiteral(v []float32) string {
	var sb strings.Builder
	sb.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatFloat(float64(f), 'f', 6, 32))
	}
	sb.WriteByte(']')
	return sb.String()
}

// emptyToNil 把空串转成 NULL（$3::uuid IS NULL 分支用于「无成员身份」的系统调用）。
func emptyToNil(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// resolveGroupTeam 决定群聊的作用域团队：
//   - 非群聊 → 空（条件不生效）
//   - 群已绑定部门 → 用它（可能为空串 = 租户公开；与提问人团队不同即交集为空）
//   - 群未绑定 → 回退提问人本人团队（allowedTeams 的第 0 项）
func resolveGroupTeam(groupScope bool, groupTeam, callerTeam string) string {
	if !groupScope {
		return ""
	}
	if groupTeam != "" {
		return groupTeam
	}
	return callerTeam
}

// callerTeamOf 取可见部门集合里的第 0 项 = 调用者本人所属团队（visibleTeams 的契约）。
func callerTeamOf(allowedTeams []string) string {
	if len(allowedTeams) == 0 {
		return ""
	}
	return allowedTeams[0]
}
