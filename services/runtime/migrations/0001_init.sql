-- +goose Up
-- runtime 干净初始化（从历史迁移 squash；只含保留表与列）。
-- 生成方式：旧迁移全量应用 → 删除废弃表/列 → pg_dump --schema-only → 去版本表。

CREATE TABLE rt.conversation (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    employee_id uuid NOT NULL,
    conversation_key text NOT NULL,
    summary_json jsonb,
    summary_upto_seq bigint,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE rt.outbox (
    id uuid NOT NULL,
    topic text NOT NULL,
    tag text NOT NULL,
    sharding_key text NOT NULL,
    payload jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    published_at timestamp with time zone,
    attempts integer DEFAULT 0 NOT NULL,
    last_error text
);

CREATE TABLE rt.pending_approval (
    id uuid NOT NULL,
    run_id uuid NOT NULL,
    node_id text NOT NULL,
    task_id text NOT NULL,
    channel_id uuid,
    chat_id text,
    thread_id text,
    provider_message_id text,
    card_state jsonb DEFAULT '{}'::jsonb NOT NULL,
    deadline timestamp with time zone NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    decided_by uuid,
    decided_at timestamp with time zone,
    decision text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    interaction_kind text DEFAULT 'approval'::text NOT NULL,
    payload_json jsonb DEFAULT '{}'::jsonb NOT NULL,
    response_json jsonb
);

CREATE TABLE rt.run (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    employee_id uuid NOT NULL,
    employee_version_id uuid NOT NULL,
    dsl_hash text NOT NULL,
    conversation_id uuid,
    source text NOT NULL,
    status text NOT NULL,
    idempotency_key text NOT NULL,
    version bigint DEFAULT 0 NOT NULL,
    current_checkpoint_id uuid,
    inputs jsonb NOT NULL,
    principal jsonb NOT NULL,
    budget jsonb NOT NULL,
    usage jsonb DEFAULT '{}'::jsonb NOT NULL,
    root_trace_id text,
    last_span_ctx text,
    error_code text,
    error_detail jsonb,
    outputs jsonb,
    last_seq bigint DEFAULT 0 NOT NULL,
    started_at timestamp with time zone,
    finished_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    permission_mode text DEFAULT ''::text NOT NULL,
    env text DEFAULT 'prod'::text NOT NULL,
    agent_owner uuid,
    chat_type text DEFAULT 'p2p'::text NOT NULL,
    trace_id text DEFAULT ''::text NOT NULL,
    linked_span_ctx text DEFAULT ''::text NOT NULL,
    workspace_id text DEFAULT ''::text NOT NULL
);

CREATE TABLE rt.run_checkpoint (
    id uuid NOT NULL,
    run_id uuid NOT NULL,
    seq bigint NOT NULL,
    state jsonb NOT NULL,
    state_hash text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE rt.run_event (
    run_id uuid NOT NULL,
    seq bigint NOT NULL,
    event_id uuid NOT NULL,
    type text NOT NULL,
    data jsonb NOT NULL,
    trace_id text,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE rt.user_memory (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    agent_id uuid NOT NULL,
    user_id uuid NOT NULL,
    category text DEFAULT 'fact'::text NOT NULL,
    content text NOT NULL,
    source_run_id uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    embedding ext.vector(384)
);

ALTER TABLE ONLY rt.conversation
    ADD CONSTRAINT conversation_pkey PRIMARY KEY (id);

ALTER TABLE ONLY rt.conversation
    ADD CONSTRAINT conversation_tenant_id_conversation_key_key UNIQUE (tenant_id, conversation_key);

ALTER TABLE ONLY rt.outbox
    ADD CONSTRAINT outbox_pkey PRIMARY KEY (id);

ALTER TABLE ONLY rt.pending_approval
    ADD CONSTRAINT pending_approval_pkey PRIMARY KEY (id);

ALTER TABLE ONLY rt.pending_approval
    ADD CONSTRAINT pending_approval_run_id_task_id_key UNIQUE (run_id, task_id);

ALTER TABLE ONLY rt.run_checkpoint
    ADD CONSTRAINT run_checkpoint_pkey PRIMARY KEY (id);

ALTER TABLE ONLY rt.run_checkpoint
    ADD CONSTRAINT run_checkpoint_run_id_seq_key UNIQUE (run_id, seq);

ALTER TABLE ONLY rt.run_event
    ADD CONSTRAINT run_event_pkey PRIMARY KEY (run_id, seq);

ALTER TABLE ONLY rt.run
    ADD CONSTRAINT run_pkey PRIMARY KEY (id);

ALTER TABLE ONLY rt.run
    ADD CONSTRAINT run_tenant_id_idempotency_key_key UNIQUE (tenant_id, idempotency_key);

ALTER TABLE ONLY rt.user_memory
    ADD CONSTRAINT user_memory_pkey PRIMARY KEY (id);

CREATE INDEX idx_rt_run_agent_owner ON rt.run USING btree (tenant_id, agent_owner) WHERE (agent_owner IS NOT NULL);

CREATE INDEX idx_rt_run_trace ON rt.run USING btree (tenant_id, trace_id) WHERE (trace_id <> ''::text);

CREATE INDEX idx_rt_user_memory_owner ON rt.user_memory USING btree (tenant_id, agent_id, user_id, updated_at DESC);

CREATE INDEX idx_rt_user_memory_vec ON rt.user_memory USING hnsw (embedding ext.vector_cosine_ops) WHERE (embedding IS NOT NULL);

CREATE INDEX outbox_unpublished_idx ON rt.outbox USING btree (created_at) WHERE (published_at IS NULL);

CREATE INDEX run_status_idx ON rt.run USING btree (status) WHERE (status = ANY (ARRAY['queued'::text, 'running'::text, 'paused'::text]));

CREATE INDEX run_tenant_id_created_at_idx ON rt.run USING btree (tenant_id, created_at DESC);

-- +goose Down
-- 重建需 make clean 后重新 migrate；这里显式清空本 schema 的业务表。
