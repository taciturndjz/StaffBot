-- +goose Up
-- capability-hub 干净初始化（从历史迁移 squash；只含保留表与列）。
-- 生成方式：旧迁移全量应用 → 删除废弃表/列 → pg_dump --schema-only → 去版本表。

CREATE TABLE cap.mcp_server (
    id text NOT NULL,
    tenant_id text NOT NULL,
    name text NOT NULL,
    endpoint_url text NOT NULL,
    auth_mode text DEFAULT 'none'::text NOT NULL,
    credentials_enc bytea,
    enabled boolean DEFAULT true NOT NULL,
    timeout_ms integer DEFAULT 15000 NOT NULL,
    created_by text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cap.skill (
    id text NOT NULL,
    tenant_id text NOT NULL,
    name text NOT NULL,
    version text DEFAULT 'v1'::text NOT NULL,
    description text NOT NULL,
    body_md text NOT NULL,
    created_by text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cap.tool_audit (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    run_id uuid NOT NULL,
    workspace_id text DEFAULT ''::text NOT NULL,
    tool_name text NOT NULL,
    args_hash text DEFAULT ''::text NOT NULL,
    subject_id text DEFAULT ''::text NOT NULL,
    decision text DEFAULT 'allow'::text NOT NULL,
    error_kind text DEFAULT ''::text NOT NULL,
    duration_ms integer DEFAULT 0 NOT NULL,
    artifact_ref text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    degraded boolean DEFAULT false NOT NULL
);

CREATE TABLE cap.workspace_session (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    workspace_id text NOT NULL,
    container_id text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'creating'::text NOT NULL,
    last_error text DEFAULT ''::text NOT NULL,
    last_active_at timestamp with time zone DEFAULT now() NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY cap.mcp_server
    ADD CONSTRAINT mcp_server_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cap.mcp_server
    ADD CONSTRAINT mcp_server_tenant_id_name_key UNIQUE (tenant_id, name);

ALTER TABLE ONLY cap.skill
    ADD CONSTRAINT skill_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cap.skill
    ADD CONSTRAINT skill_tenant_id_name_key UNIQUE (tenant_id, name);

ALTER TABLE ONLY cap.tool_audit
    ADD CONSTRAINT tool_audit_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cap.workspace_session
    ADD CONSTRAINT workspace_session_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cap.workspace_session
    ADD CONSTRAINT workspace_session_tenant_id_workspace_id_key UNIQUE (tenant_id, workspace_id);

CREATE INDEX mcp_server_tenant ON cap.mcp_server USING btree (tenant_id);

CREATE INDEX skill_tenant ON cap.skill USING btree (tenant_id, updated_at DESC);

CREATE INDEX tool_audit_recent ON cap.tool_audit USING btree (tenant_id, created_at DESC);

CREATE INDEX tool_audit_run ON cap.tool_audit USING btree (run_id, created_at DESC);

CREATE INDEX workspace_session_lru ON cap.workspace_session USING btree (status, last_active_at);

-- +goose Down
-- 重建需 make clean 后重新 migrate；这里显式清空本 schema 的业务表。
