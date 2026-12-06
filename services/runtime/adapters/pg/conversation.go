package pg

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"staffbot/kit/idgen"
	"staffbot/services/runtime/domain"
)

type summaryBlob struct {
	Summary string `json:"summary"`
}

func (s *Store) GetConversationSummary(ctx context.Context, tenantID, employeeID, conversationKey string) (*domain.ConversationSummary, error) {
	if conversationKey == "" {
		return nil, nil
	}
	var out domain.ConversationSummary
	var rawText string
	var upto int64
	err := s.pool.QueryRow(ctx, `
SELECT id::text, tenant_id::text, employee_id::text, conversation_key,
       COALESCE(summary_json::text,'{}'), COALESCE(summary_upto_seq,0)
FROM rt.conversation
WHERE tenant_id=$1 AND employee_id=$2 AND conversation_key=$3`,
		tenantID, employeeID, conversationKey).Scan(&out.ID, &out.TenantID, &out.EmployeeID, &out.ConversationKey, &rawText, &upto)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var blob summaryBlob
	if json.Unmarshal([]byte(rawText), &blob) == nil && blob.Summary != "" {
		out.Summary = blob.Summary
	} else if rawText != "" && rawText != "{}" && rawText != "null" {
		out.Summary = rawText
	}
	out.CompactedTurns = upto
	return &out, nil
}

func (s *Store) SaveConversationSummary(ctx context.Context, sum *domain.ConversationSummary) error {
	if sum == nil || sum.ConversationKey == "" {
		return nil
	}
	id := sum.ID
	if id == "" {
		id = idgen.New()
	}
	raw, _ := json.Marshal(summaryBlob{Summary: sum.Summary})
	_, err := s.pool.Exec(ctx, `
INSERT INTO rt.conversation (id, tenant_id, employee_id, conversation_key, summary_json, summary_upto_seq)
VALUES ($1, $2, $3, $4, $5::jsonb, $6)
ON CONFLICT (tenant_id, conversation_key) DO UPDATE
SET employee_id=EXCLUDED.employee_id, summary_json=EXCLUDED.summary_json,
    summary_upto_seq=EXCLUDED.summary_upto_seq, updated_at=now()`,
		id, sum.TenantID, sum.EmployeeID, sum.ConversationKey, string(raw), sum.CompactedTurns)
	return err
}

func (s *Store) ListCompletedTurns(ctx context.Context, tenantID, employeeID, conversationKey, excludeRunID string, limit int) ([]domain.TurnPair, error) {
	if conversationKey == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 60
	}
	rows, err := s.pool.Query(ctx, `
SELECT id::text, COALESCE(inputs->>'text',''), COALESCE(outputs->>'answer','')
FROM (
  SELECT id, inputs, outputs, created_at
  FROM rt.run
  WHERE tenant_id=$1
    AND employee_id=$2
    AND status='succeeded'
    AND inputs->>'conversation_key'=$3
    AND ($4='' OR id::text<>$4)
  ORDER BY created_at DESC
  LIMIT $5
) sub
ORDER BY created_at ASC`,
		tenantID, employeeID, conversationKey, excludeRunID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.TurnPair
	for rows.Next() {
		var tp domain.TurnPair
		if err := rows.Scan(&tp.RunID, &tp.UserText, &tp.Assistant); err != nil {
			return nil, err
		}
		if tp.UserText != "" || tp.Assistant != "" {
			out = append(out, tp)
		}
	}
	return out, rows.Err()
}
