-- +goose Up
-- trigger-svc 干净初始化（从历史迁移 squash；只含保留表与列）。
-- 生成方式：旧迁移全量应用 → 删除废弃表/列 → pg_dump --schema-only → 去版本表。

CREATE TABLE trg.schedule (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    employee_id uuid,
    version_id uuid,
    mode text DEFAULT 'visual'::text NOT NULL,
    cron text NOT NULL,
    timezone text DEFAULT 'UTC'::text NOT NULL,
    prompt text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'enabled'::text NOT NULL,
    next_run_at timestamp with time zone NOT NULL,
    last_run_at timestamp with time zone,
    last_error text DEFAULT ''::text NOT NULL,
    last_run_id text DEFAULT ''::text NOT NULL,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    retry_count integer DEFAULT 0 NOT NULL,
    missed_count integer DEFAULT 0 NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    visibility text DEFAULT 'private'::text NOT NULL,
    cloned_from uuid
);

CREATE TABLE trg.trigger_log (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    source_kind text NOT NULL,
    source_id uuid NOT NULL,
    employee_id uuid,
    fingerprint text DEFAULT ''::text NOT NULL,
    status text NOT NULL,
    run_id uuid,
    reason text DEFAULT ''::text NOT NULL,
    triggered_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY trg.schedule
    ADD CONSTRAINT schedule_pkey PRIMARY KEY (id);

ALTER TABLE ONLY trg.trigger_log
    ADD CONSTRAINT trigger_log_pkey PRIMARY KEY (id);

CREATE INDEX idx_trg_schedule_due ON trg.schedule USING btree (next_run_at) WHERE (status = 'enabled'::text);

CREATE INDEX idx_trg_schedule_public ON trg.schedule USING btree (tenant_id, created_at DESC) WHERE (visibility = 'public'::text);

CREATE INDEX idx_trg_trigger_log_source ON trg.trigger_log USING btree (tenant_id, source_kind, source_id, triggered_at DESC);

CREATE INDEX idx_trg_trigger_log_window ON trg.trigger_log USING btree (tenant_id, triggered_at DESC);

-- +goose Down
-- 重建需 make clean 后重新 migrate；这里显式清空本 schema 的业务表。
