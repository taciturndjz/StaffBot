// 知识源（cp.knowledge_source）的 pgx 实现。
// 幂等键是 (tenant_id, provider, target)：同一篇飞书文档重复添加只更新快照。
package pg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"staffbot/services/control-plane/domain"
)

const knowledgeCols = `SELECT id,tenant_id,provider,target,kind,title,markdown,chars,chunks,revision,status,error,
COALESCE(created_by::text,''),created_at,synced_at
FROM cp.knowledge_source`

func scanKnowledge(row pgx.Row) (*domain.KnowledgeSource, error) {
	var k domain.KnowledgeSource
	var createdAt, syncedAt time.Time
	err := row.Scan(&k.ID, &k.TenantID, &k.Provider, &k.Target, &k.Kind, &k.Title, &k.Markdown,
		&k.Chars, &k.Chunks, &k.Revision, &k.Status, &k.Error, &k.CreatedBy, &createdAt, &syncedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	k.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	k.SyncedAt = syncedAt.UTC().Format(time.RFC3339)
	return &k, nil
}

func (s *Store) ListKnowledgeSources(ctx context.Context, tenantID string) ([]domain.KnowledgeSource, error) {
	rows, err := s.Pool.Query(ctx, knowledgeCols+` WHERE tenant_id=$1 ORDER BY created_at DESC LIMIT 200`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.KnowledgeSource{}
	for rows.Next() {
		k, err := scanKnowledge(rows)
		if err != nil {
			return nil, err
		}
		k.Markdown = ""
		out = append(out, *k)
	}
	return out, rows.Err()
}

func (s *Store) GetKnowledgeSource(ctx context.Context, tenantID, id string) (*domain.KnowledgeSource, error) {
	return scanKnowledge(s.Pool.QueryRow(ctx, knowledgeCols+` WHERE tenant_id=$1 AND id=$2`, tenantID, id))
}

func (s *Store) KnowledgeSourceByTarget(ctx context.Context, tenantID, provider, target string) (*domain.KnowledgeSource, error) {
	return scanKnowledge(s.Pool.QueryRow(ctx, knowledgeCols+` WHERE tenant_id=$1 AND provider=$2 AND target=$3`, tenantID, provider, target))
}

func (s *Store) UpsertKnowledgeSource(ctx context.Context, k *domain.KnowledgeSource) error {
	var createdBy any
	if k.CreatedBy != "" {
		createdBy = k.CreatedBy
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO cp.knowledge_source
(id,tenant_id,provider,target,kind,title,markdown,chars,chunks,revision,status,error,created_by,synced_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,now())
ON CONFLICT (tenant_id,provider,target) DO UPDATE SET
  kind=EXCLUDED.kind,title=EXCLUDED.title,markdown=EXCLUDED.markdown,chars=EXCLUDED.chars,chunks=EXCLUDED.chunks,
  revision=EXCLUDED.revision,status=EXCLUDED.status,error=EXCLUDED.error,synced_at=now(),
  id=cp.knowledge_source.id`,
		k.ID, k.TenantID, k.Provider, k.Target, k.Kind, k.Title, k.Markdown, k.Chars, k.Chunks, k.Revision, k.Status, k.Error, createdBy)
	return err
}

func (s *Store) DeleteKnowledgeSource(ctx context.Context, tenantID, id string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM cp.knowledge_source WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}
