// Package pg 是 runtime 的 pgx 适配器（手写 SQL，见 W1.7 设计 §3 取舍）。
package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/kit/idgen"
	"staffbot/services/runtime/domain"
)

type Store struct {
	pool  *pgxpool.Pool
	topic string // outbox 投递的 stream 名（契约 §6.1）
}

func New(pool *pgxpool.Pool, topic string) *Store {
	if topic == "" {
		topic = "sb-run-events"
	}
	return &Store{pool: pool, topic: topic}
}

func fmtTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// jsonArg 把 JSON 字节转成 string：pgx 对 jsonb 目标用 text 参数最稳（[]byte 会被当 bytea）。
func jsonArg(b []byte) string {
	if len(b) == 0 || !json.Valid(b) {
		return "{}"
	}
	return string(b)
}

func (s *Store) CreateRun(ctx context.Context, r *domain.Run) (*domain.Run, bool, error) {
	tag, err := s.pool.Exec(ctx, `
INSERT INTO rt.run (id,tenant_id,employee_id,employee_version_id,dsl_hash,source,status,idempotency_key,inputs,principal,budget,permission_mode,env,agent_owner,chat_type,trace_id,workspace_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
ON CONFLICT (tenant_id,idempotency_key) DO NOTHING`,
		r.ID, r.TenantID, r.EmployeeID, r.EmployeeVersionID, r.DSLHash, r.Source, string(r.Status),
		r.IdempotencyKey, jsonArg(r.Inputs), jsonArg(r.Principal), jsonArg(r.Budget), r.PermissionMode,
		firstNonEmptyStr(r.Env, "prod"), emptyToNil(r.AgentOwner), firstNonEmptyStr(r.ChatType, "p2p"),
		r.TraceID, r.WorkspaceID)
	if err != nil {
		return nil, false, err
	}
	if tag.RowsAffected() == 1 {
		return nil, true, nil
	}
	got, err := s.GetRunByKey(ctx, r.TenantID, r.IdempotencyKey)
	return got, false, err
}

func (s *Store) GetRunByKey(ctx context.Context, tenantID, key string) (*domain.Run, error) {
	return s.scanRun(s.pool.QueryRow(ctx, runCols+` WHERE tenant_id=$1 AND idempotency_key=$2`, tenantID, key))
}

// Conversations 列控制台会话（studio| 前缀）：标题取该会话首条提问。
func (s *Store) Conversations(ctx context.Context, tenantID, employeeID, memberID string, limit int) ([]domain.ConversationBrief, error) {
	if memberID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
SELECT inputs->>'conversation_key' AS k,
       COALESCE((array_agg(COALESCE(inputs->>'text','') ORDER BY created_at ASC))[1], ''),
       count(*)::int,
       (extract(epoch from max(created_at))*1000)::bigint
FROM rt.run
WHERE tenant_id=$1 AND employee_id=$2 AND principal->>'memberId'=$3
  AND inputs->>'conversation_key' LIKE 'studio|%'
GROUP BY 1
ORDER BY 4 DESC
LIMIT $4`, tenantID, employeeID, memberID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ConversationBrief, 0, limit)
	for rows.Next() {
		var c domain.ConversationBrief
		if err := rows.Scan(&c.Key, &c.Title, &c.Runs, &c.LastAtMS); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ConversationRuns 取某成员在某 Agent 某会话里的 run（时间升序，供控制台回放）。
// 直接查 rt.run：rt.conversation 表从未被写入（conversation_id 全为 NULL），
// 另造一张没人写的表只会再造一个「历史不见了」的坑。
func (s *Store) ConversationRuns(ctx context.Context, tenantID, employeeID, conversationKey, memberID string, limit int) ([]domain.ConversationRun, error) {
	if memberID == "" || conversationKey == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
SELECT id::text, status, COALESCE(inputs->>'text',''), COALESCE(outputs->>'answer',''),
       COALESCE(error_code,''), (extract(epoch from created_at)*1000)::bigint
FROM rt.run
WHERE tenant_id=$1 AND employee_id=$2 AND inputs->>'conversation_key'=$3 AND principal->>'memberId'=$4
ORDER BY created_at ASC
LIMIT $5`, tenantID, employeeID, conversationKey, memberID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ConversationRun, 0, limit)
	for rows.Next() {
		var r domain.ConversationRun
		if err := rows.Scan(&r.RunID, &r.Status, &r.Question, &r.Answer, &r.ErrorCode, &r.CreatedAtMS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRun(ctx context.Context, id string) (*domain.Run, error) {
	return s.scanRun(s.pool.QueryRow(ctx, runCols+` WHERE id=$1`, id))
}

const runCols = `SELECT id,tenant_id,employee_id,employee_version_id,dsl_hash,source,permission_mode,env,
COALESCE(agent_owner::text,''),chat_type,status,idempotency_key,version,
inputs,principal,budget,usage,outputs,COALESCE(error_code,''),COALESCE(error_detail::text,''),last_seq,
started_at,finished_at,created_at,trace_id,linked_span_ctx,workspace_id FROM rt.run`

type rowScanner interface{ Scan(dest ...any) error }

func (s *Store) scanRun(row rowScanner) (*domain.Run, error) {
	var r domain.Run
	var started, finished *time.Time
	var created time.Time
	var outputs []byte
	var status string
	if err := row.Scan(&r.ID, &r.TenantID, &r.EmployeeID, &r.EmployeeVersionID, &r.DSLHash, &r.Source, &r.PermissionMode,
		&r.Env, &r.AgentOwner, &r.ChatType, &status,
		&r.IdempotencyKey, &r.Version, &r.Inputs, &r.Principal, &r.Budget, &r.Usage, &outputs,
		&r.ErrorCode, &r.ErrorDetail, &r.LastSeq, &started, &finished, &created,
		&r.TraceID, &r.LinkedSpanCtx, &r.WorkspaceID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	r.Status = domain.Status(status)
	r.Outputs = outputs
	if started != nil {
		v := fmtTime(*started)
		r.StartedAt = &v
	}
	if finished != nil {
		v := fmtTime(*finished)
		r.FinishedAt = &v
	}
	r.CreatedAt = fmtTime(created)
	return &r, nil
}

func (s *Store) UpdateStatus(ctx context.Context, id string, from []domain.Status, to domain.Status, version int64) (int64, bool, error) {
	strs := make([]string, len(from))
	for i, st := range from {
		strs[i] = string(st)
	}
	var newVersion int64
	err := s.pool.QueryRow(ctx, `
UPDATE rt.run SET status=$3, version=version+1, updated_at=now(),
  started_at = CASE WHEN $3='running' AND started_at IS NULL THEN now() ELSE started_at END,
  finished_at = CASE WHEN $3 IN ('succeeded','failed','cancelled') THEN now() ELSE finished_at END
WHERE id=$1 AND status = ANY($2) AND version=$4
RETURNING version`, id, strs, string(to), version).Scan(&newVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return newVersion, err == nil, err
}

func (s *Store) Finish(ctx context.Context, id string, status domain.Status, outputs []byte, errorCode, errorDetail string, version int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE rt.run SET status=$3, outputs=$4, error_code=NULLIF($5,''),
error_detail=CASE WHEN $6='' THEN NULL ELSE to_jsonb($6) END,
finished_at=now(), updated_at=now(), version=version+1
WHERE id=$1 AND status='running' AND version=$2`,
		id, version, string(status), jsonArg(outputs), errorCode, errorDetail)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// AppendEvents 在同一事务里写事件与 outbox，保证"落库即必达"（Relay 只负责补发）。
func (s *Store) AppendEvents(ctx context.Context, events []domain.Event) (int64, error) {
	if len(events) == 0 {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var maxSeq int64
	for _, e := range events {
		at := time.UnixMilli(e.OccurredAtMS)
		data := jsonArg(e.Data)
		if _, err := tx.Exec(ctx, `
INSERT INTO rt.run_event (run_id,seq,event_id,type,data,trace_id,occurred_at)
VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (run_id,seq) DO NOTHING`,
			e.RunID, e.Seq, e.EventID, e.Type, data, e.TraceID, at); err != nil {
			return 0, fmt.Errorf("append event %d: %w", e.Seq, err)
		}
		envelope, _ := json.Marshal(map[string]any{
			"event_id": e.EventID, "type": e.Type, "version": 1,
			"tenant_id": e.TenantID, "run_id": e.RunID, "seq": e.Seq,
			"trace_id": e.TraceID, "occurred_at": at.UTC().Format(time.RFC3339Nano),
			"data": json.RawMessage(data),
		})
		if _, err := tx.Exec(ctx, `
INSERT INTO rt.outbox (id,topic,tag,sharding_key,payload)
VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
			idgen.New(), s.topic, e.Type, e.RunID, string(envelope)); err != nil {
			return 0, fmt.Errorf("append outbox %d: %w", e.Seq, err)
		}
		if e.Seq > maxSeq {
			maxSeq = e.Seq
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE rt.run SET last_seq=GREATEST(last_seq,$2), updated_at=now() WHERE id=$1`, events[0].RunID, maxSeq); err != nil {
		return 0, err
	}
	return maxSeq, tx.Commit(ctx)
}

// UnpublishedOutbox 取待投递信封：永不过期（事件不丢），但按失败次数线性退避，
// 避免 broker 长时间不可用时 relay 空转（attempts=5 → 5s 后才重试，上限 1h）。
func (s *Store) UnpublishedOutbox(ctx context.Context, limit int) ([]domain.Outbox, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id,topic,tag,sharding_key,payload,attempts FROM rt.outbox
WHERE published_at IS NULL
  AND created_at + LEAST(attempts, 3600) * interval '1 second' <= now()
ORDER BY created_at, id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Outbox
	for rows.Next() {
		var o domain.Outbox
		if err := rows.Scan(&o.ID, &o.Topic, &o.Tag, &o.ShardingKey, &o.Payload, &o.Attempts); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) MarkOutboxPublished(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE rt.outbox SET published_at=now() WHERE id=$1`, id)
	return err
}

func (s *Store) MarkOutboxFailed(ctx context.Context, id, reason string) error {
	_, err := s.pool.Exec(ctx, `UPDATE rt.outbox SET attempts=attempts+1, last_error=$2 WHERE id=$1`, id, reason)
	return err
}

// StaleRuns 是崩溃补偿的输入：超过 age 没有任何更新的 queued/running。
func (s *Store) StaleRuns(ctx context.Context, age time.Duration, limit int) ([]domain.Run, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id,tenant_id,status,version FROM rt.run
WHERE status IN ('queued','running') AND updated_at < now() - make_interval(secs => $1)
ORDER BY updated_at LIMIT $2`, int(age.Seconds()), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Run
	for rows.Next() {
		var r domain.Run
		var st string
		if err := rows.Scan(&r.ID, &r.TenantID, &st, &r.Version); err != nil {
			return nil, err
		}
		r.Status = domain.Status(st)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListEvents(ctx context.Context, runID string, fromSeq int64) ([]domain.Event, error) {
	rows, err := s.pool.Query(ctx, `
SELECT seq,event_id,type,data,COALESCE(trace_id,''),occurred_at FROM rt.run_event
WHERE run_id=$1 AND seq > $2 ORDER BY seq`, runID, fromSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Event
	for rows.Next() {
		var e domain.Event
		var at time.Time
		if err := rows.Scan(&e.Seq, &e.EventID, &e.Type, &e.Data, &e.TraceID, &at); err != nil {
			return nil, err
		}
		e.RunID = runID
		e.OccurredAtMS = at.UnixMilli()
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) SaveCheckpoint(ctx context.Context, cp *domain.Checkpoint, stateHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
INSERT INTO rt.run_checkpoint (id,run_id,seq,state,state_hash) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (run_id,seq) DO NOTHING`, cp.ID, cp.RunID, cp.Seq, cp.State, stateHash); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE rt.run SET current_checkpoint_id=$2, updated_at=now() WHERE id=$1`, cp.RunID, cp.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) LatestCheckpoint(ctx context.Context, runID string) (*domain.Checkpoint, error) {
	var cp domain.Checkpoint
	err := s.pool.QueryRow(ctx, `SELECT id,seq,state FROM rt.run_checkpoint WHERE run_id=$1 ORDER BY seq DESC LIMIT 1`, runID).
		Scan(&cp.ID, &cp.Seq, &cp.State)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &cp, err
}

func (s *Store) CreatePending(ctx context.Context, p *domain.PendingApproval) error {
	deadline, err := time.Parse(time.RFC3339, p.Deadline)
	if err != nil {
		return err
	}
	card := jsonArg(p.CardState)
	payload := jsonArg(p.PayloadJSON)
	response := jsonArg(p.ResponseJSON)
	_, err = s.pool.Exec(ctx, `
INSERT INTO rt.pending_approval (id,run_id,node_id,task_id,channel_id,chat_id,thread_id,card_state,deadline,status,interaction_kind,payload_json,response_json)
VALUES ($1,$2,$3,$4,NULLIF($5,'')::uuid,NULLIF($6,''),NULLIF($7,''),$8,$9,'pending',$10,$11,NULLIF($12,'{}')::jsonb)
ON CONFLICT (run_id,task_id) DO NOTHING`,
		p.ID, p.RunID, p.NodeID, p.TaskID, p.ChannelID, p.ChatID, p.ThreadID, card, deadline,
		firstNonEmptyStr(p.InteractionKind, "approval"), payload, response)
	return err
}

func (s *Store) PendingByTask(ctx context.Context, runID, taskID string) (*domain.PendingApproval, error) {
	var p domain.PendingApproval
	var deadline time.Time
	var created time.Time
	err := s.pool.QueryRow(ctx, `
SELECT p.id,p.run_id,COALESCE(r.employee_id::text,''),p.node_id,p.task_id,COALESCE(p.card_state->>'title',''),COALESCE(p.card_state->>'body',''),
       p.status,COALESCE(p.channel_id::text,''),COALESCE(p.chat_id,''),COALESCE(p.thread_id,''),p.card_state,p.deadline,p.status,p.created_at,
       p.interaction_kind, COALESCE(p.payload_json::text,'{}'), COALESCE(p.response_json::text,'')
FROM rt.pending_approval p LEFT JOIN rt.run r ON r.id=p.run_id
WHERE p.run_id=$1 AND p.task_id=$2`, runID, taskID).
		Scan(&p.ID, &p.RunID, &p.EmployeeID, &p.NodeID, &p.TaskID, &p.Title, &p.Body, &p.Status,
			&p.ChannelID, &p.ChatID, &p.ThreadID, &p.CardState, &deadline, &p.Decision, &created,
			&p.InteractionKind, &p.PayloadJSON, &p.ResponseJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Deadline = fmtTime(deadline)
	p.CreatedAt = fmtTime(created)
	return &p, nil
}

func (s *Store) ExpiredPending(ctx context.Context, now time.Time, limit int) ([]domain.PendingApproval, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
SELECT p.id,p.run_id,COALESCE(r.employee_id::text,''),p.node_id,p.task_id,COALESCE(p.card_state->>'title',''),COALESCE(p.card_state->>'body',''),
       p.status,p.deadline,COALESCE(p.card_state::text,'{}')
FROM rt.pending_approval p LEFT JOIN rt.run r ON r.id=p.run_id
WHERE p.status='pending' AND p.deadline <= $1
ORDER BY p.deadline ASC LIMIT $2`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.PendingApproval
	for rows.Next() {
		var p domain.PendingApproval
		var card string
		var deadline time.Time
		if err := rows.Scan(&p.ID, &p.RunID, &p.EmployeeID, &p.NodeID, &p.TaskID, &p.Title, &p.Body,
			&p.Status, &deadline, &card); err != nil {
			return nil, err
		}
		p.Deadline = fmtTime(deadline)
		p.CardState = []byte(card)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DecidePending(ctx context.Context, runID, taskID, status, decision, decidedBy string, response []byte) (bool, error) {
	decidedUUID := ""
	if idgen.Valid(decidedBy) {
		decidedUUID = decidedBy
	}
	tag, err := s.pool.Exec(ctx, `
UPDATE rt.pending_approval SET status=$3, decision=$4, decided_by=NULLIF($5,'')::uuid, decided_at=now(), updated_at=now(),
  response_json = COALESCE(NULLIF($6,'')::jsonb, response_json)
WHERE run_id=$1 AND task_id=$2 AND status='pending'`, runID, taskID, status, decision, decidedUUID, response)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) ListPending(ctx context.Context, tenantID, employeeID, status string) ([]domain.PendingApproval, error) {
	rows, err := s.pool.Query(ctx, `
SELECT p.id,p.run_id,COALESCE(r.employee_id::text,''),p.node_id,p.task_id,COALESCE(p.card_state->>'title',''),COALESCE(p.card_state->>'body',''),
       p.status,COALESCE(p.channel_id::text,''),COALESCE(p.chat_id,''),COALESCE(p.thread_id,''),p.deadline,p.created_at,
       COALESCE(r.employee_id::text,''),p.interaction_kind,COALESCE(p.payload_json::text,'{}'),COALESCE(p.card_state::text,'{}')
FROM rt.pending_approval p
JOIN rt.run r ON r.id=p.run_id
WHERE r.tenant_id=$1 AND ($2='' OR r.employee_id::text=$2) AND ($3='' OR p.status=$3)
ORDER BY p.created_at DESC LIMIT 200`, tenantID, employeeID, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.PendingApproval
	for rows.Next() {
		var p domain.PendingApproval
		var deadline, created time.Time
		var emp string
		var card string
		if err := rows.Scan(&p.ID, &p.RunID, &p.EmployeeID, &p.NodeID, &p.TaskID, &p.Title, &p.Body, &p.Status,
			&p.ChannelID, &p.ChatID, &p.ThreadID, &deadline, &created, &emp,
			&p.InteractionKind, &p.PayloadJSON, &card); err != nil {
			return nil, err
		}
		p.Deadline = fmtTime(deadline)
		p.CreatedAt = fmtTime(created)
		p.CardState = []byte(card)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListPendingInteractions 返回某 run 当前挂起中的交互（HITL 恢复时按 interaction_kind 分派）。
func (s *Store) ListPendingInteractions(ctx context.Context, runID string) ([]domain.PendingApproval, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id,node_id,task_id,interaction_kind,COALESCE(payload_json::text,'{}'),deadline,status
FROM rt.pending_approval WHERE run_id=$1 AND status='pending' ORDER BY created_at`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.PendingApproval
	for rows.Next() {
		var p domain.PendingApproval
		var deadline time.Time
		if err := rows.Scan(&p.ID, &p.NodeID, &p.TaskID, &p.InteractionKind, &p.PayloadJSON, &deadline, &p.Status); err != nil {
			return nil, err
		}
		p.RunID = runID
		p.Deadline = fmtTime(deadline)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---------- 长期用户记忆（rt.user_memory） ----------

// ListUserMemories 是 Top-K 读取：先用提问里的关键词做词面匹配，再按最近更新排序。
// ponytail: 走词面匹配而不是向量（本地哈希向量对短句几乎无区分度）；
// 接入真 embedding 后再换成 pgvector 索引，接口不变。
func (s *Store) ListUserMemories(ctx context.Context, tenantID, agentID, userID, query string, limit int) ([]domain.UserMemory, error) {
	if limit <= 0 {
		limit = 5
	}
	// 混合召回：向量余弦 + 词面命中加权。
	//
	// (tenant_id, agent_id, user_id) 三个等值条件**永远**在最前：召回方式怎么变都不能
	// 破坏隔离（跨用户召回 = 越权，不是"召回不准"）。
	//
	// embedding IS NULL 的历史老行：向量相似度按 0 算，词面分照常参与加权 →
	// 平滑升级，不需要回填脚本，也不会"升级后老记忆全搜不到"。
	vec := domain.MemoryVectorLiteral(domain.LocalVector(query))
	if strings.TrimSpace(query) == "" {
		vec = ""
	}
	rows, err := s.pool.Query(ctx, `
SELECT id,tenant_id,agent_id,user_id,category,content,COALESCE(source_run_id::text,''),updated_at FROM (
  SELECT id,tenant_id,agent_id,user_id,category,content,source_run_id,updated_at,
    (CASE WHEN $6='' THEN 0 ELSE COALESCE(1 - (embedding <=> $6::vector), 0) END)
    + (CASE WHEN content ILIKE ANY($5::text[]) THEN 0.6 ELSE 0 END) AS recall_score
  FROM rt.user_memory
  WHERE tenant_id=$1::uuid AND agent_id=$2::uuid AND user_id=$3::uuid
) m
WHERE $4='' OR m.recall_score >= $8
ORDER BY m.recall_score DESC, m.updated_at DESC
LIMIT $7`,
		tenantID, agentID, userID, query, keywordPatterns(query), vec, limit, memoryRecallFloor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.UserMemory
	for rows.Next() {
		var m domain.UserMemory
		var updated time.Time
		if err := rows.Scan(&m.ID, &m.TenantID, &m.AgentID, &m.UserID, &m.Category, &m.Content, &m.SourceRunID, &updated); err != nil {
			return nil, err
		}
		m.UpdatedAt = fmtTime(updated)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListAllUserMemories 是控制台「我的记忆」列表（按人过滤，跨 Agent）。
func (s *Store) ListAllUserMemories(ctx context.Context, tenantID, userID string, limit int) ([]domain.UserMemory, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
SELECT id,tenant_id,agent_id,user_id,category,content,COALESCE(source_run_id::text,''),updated_at
FROM rt.user_memory WHERE tenant_id=$1::uuid AND user_id=$2::uuid
ORDER BY updated_at DESC LIMIT $3`, tenantID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.UserMemory
	for rows.Next() {
		var m domain.UserMemory
		var updated time.Time
		if err := rows.Scan(&m.ID, &m.TenantID, &m.AgentID, &m.UserID, &m.Category, &m.Content, &m.SourceRunID, &updated); err != nil {
			return nil, err
		}
		m.UpdatedAt = fmtTime(updated)
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddUserMemory 写入一条记忆，并把同一 (tenant,agent,user) 的条数裁剪到 limit（默认 200）。
func (s *Store) AddUserMemory(ctx context.Context, m *domain.UserMemory) error {
	if m.Category == "" {
		m.Category = "fact"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// 写入时同步落向量：读侧才能立刻用上（不需要后台回填任务）。
	// 向量化是纯函数、不失败；万一为空（content 全空白）就不写，读侧按老行走词面。
	vec := ""
	if v := domain.MemoryVectorLiteral(domain.LocalVector(m.Content)); v != "" && strings.TrimSpace(m.Content) != "" {
		vec = v
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO rt.user_memory (id,tenant_id,agent_id,user_id,category,content,source_run_id,embedding)
VALUES ($1,$2::uuid,$3::uuid,$4::uuid,$5,$6,NULLIF($7,'')::uuid,NULLIF($8,'')::vector)`,
		firstNonEmptyStr(m.ID, "00000000-0000-7000-8000-000000000000"), m.TenantID, m.AgentID, m.UserID,
		m.Category, m.Content, m.SourceRunID, vec); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
DELETE FROM rt.user_memory WHERE id IN (
  SELECT id FROM rt.user_memory WHERE tenant_id=$1::uuid AND agent_id=$2::uuid AND user_id=$3::uuid
  ORDER BY updated_at DESC OFFSET 200)`, m.TenantID, m.AgentID, m.UserID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteUserMemory 按 (tenant,user,id) 删除：本人只能删自己的记忆。
func (s *Store) DeleteUserMemory(ctx context.Context, tenantID, userID, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM rt.user_memory WHERE tenant_id=$1::uuid AND user_id=$2::uuid AND id=$3::uuid`,
		tenantID, userID, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ClearUserMemories 清空某人在某 Agent 下的全部记忆。
func (s *Store) ClearUserMemories(ctx context.Context, tenantID, agentID, userID string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM rt.user_memory WHERE tenant_id=$1::uuid AND agent_id=$2::uuid AND user_id=$3::uuid`,
		tenantID, agentID, userID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// keywordPatterns 把提问拆成 ILIKE 模式（中文按 2 字滑窗，ASCII 按空格切词）。
func keywordPatterns(q string) []string {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil
	}
	fields := strings.Fields(q)
	var out []string
	seen := map[string]bool{}
	add := func(w string) {
		w = strings.TrimSpace(w)
		if len([]rune(w)) < 2 || seen[w] {
			return
		}
		seen[w] = true
		out = append(out, "%"+w+"%")
	}
	for _, f := range fields {
		r := []rune(f)
		if len(r) <= 4 {
			add(f)
			continue
		}
		for i := 0; i+2 <= len(r) && len(out) < 8; i++ {
			add(string(r[i : i+2]))
		}
	}
	if len(out) == 0 {
		out = append(out, "%"+q+"%")
	}
	return out
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func emptyToNil(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// SetLinkedSpan 记录「暂停时刻的 traceparent」：恢复段以它为 parent（回归 #6）。
// 只写一次（暂停时），恢复后不清空 —— 它是这条 run 的历史事实。
func (s *Store) SetLinkedSpan(ctx context.Context, runID, spanCtx string) error {
	_, err := s.pool.Exec(ctx, `UPDATE rt.run SET linked_span_ctx=$2, updated_at=now() WHERE id=$1`, runID, spanCtx)
	return err
}

// memoryRecallFloor 是混合召回的最低分：低于它的记忆不进 Top-K。
//
// 没有这个下限时 `embedding IS NOT NULL` 会让**所有**写过向量的记忆都成为候选，
// 完全不相关的记忆也会被塞进系统提示（模型被无关内容带偏，用户还会以为"它记得"）。
// 0.18 的取法：本地哈希向量对无关短句的余弦一般 <0.15，部分字重合在 0.2 以上。
const memoryRecallFloor = 0.18

// RecentRunsByWorkspace 找「该成员发起、且 workspace_id 相同」的 run（H3 工作区强归属）。
//
// 判成员用「run 的 principal 里 memberId/member_id」而不是另建映射表：
// principal 是提交时钉死的身份快照，比任何后建映射都可靠。
func (s *Store) RecentRunsByWorkspace(ctx context.Context, tenantID, workspaceID, memberID string, limit int) ([]string, error) {
	if workspaceID == "" || memberID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 1
	}
	rows, err := s.pool.Query(ctx, `
SELECT id::text FROM rt.run
WHERE tenant_id=$1::uuid AND workspace_id=$2
  AND (principal->>'memberId' = $3 OR principal->>'member_id' = $3)
ORDER BY created_at DESC LIMIT $4`, tenantID, workspaceID, memberID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
