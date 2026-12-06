-- +goose Up
-- control-plane 干净初始化（从历史迁移 squash；只含保留表与列）。
-- 生成方式：旧迁移全量应用 → 删除废弃表/列 → pg_dump --schema-only → 去版本表。

CREATE TABLE cp.agent_user_mode (
    tenant_id uuid NOT NULL,
    employee_id uuid NOT NULL,
    member_id uuid NOT NULL,
    mode text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT agent_user_mode_mode_chk CHECK ((mode = ANY (ARRAY['plan'::text, 'default'::text, 'accept_edits'::text, 'bypass'::text])))
);

CREATE TABLE cp.approval_request (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    kind text NOT NULL,
    applicant_id uuid NOT NULL,
    target_type text NOT NULL,
    target_id uuid NOT NULL,
    payload jsonb DEFAULT '{}'::jsonb NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    version bigint DEFAULT 0 NOT NULL,
    reviewer_id uuid,
    review_comment text,
    reviewed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    assignee_id uuid
);

CREATE TABLE cp.audit_log (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    actor_type text NOT NULL,
    actor_id text,
    action text NOT NULL,
    resource_type text,
    resource_id text,
    decision text,
    detail jsonb DEFAULT '{}'::jsonb NOT NULL,
    trace_id text,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.channel_binding (
    id uuid NOT NULL,
    employee_id uuid NOT NULL,
    channel_id uuid NOT NULL,
    trigger_rule jsonb DEFAULT '{"require_mention": true}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.employee (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    name text NOT NULL,
    display_name text NOT NULL,
    mode text DEFAULT 'basic'::text NOT NULL,
    owner_id uuid NOT NULL,
    visibility_scope text DEFAULT 'only_me'::text NOT NULL,
    current_version_id uuid,
    status text DEFAULT 'draft'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    basic_config jsonb,
    draft_dsl jsonb,
    draft_dsl_hash text,
    team_leader_id uuid
);

CREATE TABLE cp.employee_version (
    id uuid NOT NULL,
    employee_id uuid NOT NULL,
    version bigint NOT NULL,
    basic_config jsonb,
    dsl jsonb NOT NULL,
    dsl_hash text NOT NULL,
    gate_id uuid,
    created_by uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.im_notify_config (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    channel_id uuid NOT NULL,
    chat_id text DEFAULT ''::text NOT NULL,
    chat_name text DEFAULT ''::text NOT NULL,
    on_approval_created boolean DEFAULT true NOT NULL,
    on_approval_decided boolean DEFAULT true NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.knowledge_chunk (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    source_id uuid NOT NULL,
    ord integer NOT NULL,
    heading text DEFAULT ''::text NOT NULL,
    text text NOT NULL,
    embedding ext.vector(384) NOT NULL,
    created_by uuid,
    team_name text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    content_tsv tsvector GENERATED ALWAYS AS (to_tsvector('simple'::regconfig, ((COALESCE(heading, ''::text) || ' '::text) || COALESCE(text, ''::text)))) STORED
);

CREATE TABLE cp.knowledge_source (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    provider text DEFAULT 'feishu'::text NOT NULL,
    target text NOT NULL,
    kind text DEFAULT 'docx'::text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    markdown text DEFAULT ''::text NOT NULL,
    chars integer DEFAULT 0 NOT NULL,
    revision text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'ok'::text NOT NULL,
    error text DEFAULT ''::text NOT NULL,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    synced_at timestamp with time zone DEFAULT now() NOT NULL,
    chunks integer DEFAULT 0 NOT NULL
);

CREATE TABLE cp.member (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    email text,
    display_name text NOT NULL,
    dept_ids text[] DEFAULT '{}'::text[] NOT NULL,
    acl_subjects text[] DEFAULT '{}'::text[] NOT NULL,
    perm_epoch bigint DEFAULT 1 NOT NULL,
    status text DEFAULT 'active'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    password_hash text DEFAULT ''::text NOT NULL,
    manager_id uuid,
    avatar_url text DEFAULT ''::text NOT NULL,
    team_name text DEFAULT ''::text NOT NULL
);

CREATE TABLE cp.member_favorite (
    tenant_id uuid NOT NULL,
    member_id uuid NOT NULL,
    employee_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.member_role (
    tenant_id uuid NOT NULL,
    member_id uuid NOT NULL,
    role_id uuid NOT NULL,
    granted_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.model_provider (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    provider text NOT NULL,
    credentials_enc bytea NOT NULL,
    base_url text,
    status text DEFAULT 'active'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.model_route (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    name text NOT NULL,
    strategy text DEFAULT 'primary_fallback'::text NOT NULL,
    config jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    owner_id uuid
);

CREATE TABLE cp.resource_acl (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    resource_type text NOT NULL,
    resource_id uuid NOT NULL,
    subject_type text NOT NULL,
    subject_id text NOT NULL,
    effect text DEFAULT 'allow'::text NOT NULL,
    permissions text[] DEFAULT '{}'::text[] NOT NULL,
    granted_by uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.role (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    name text NOT NULL,
    is_builtin boolean DEFAULT false NOT NULL,
    permission_keys text[] DEFAULT '{}'::text[] NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE cp.team (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    leader_id uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY cp.agent_user_mode
    ADD CONSTRAINT agent_user_mode_pkey PRIMARY KEY (tenant_id, employee_id, member_id);

ALTER TABLE ONLY cp.approval_request
    ADD CONSTRAINT approval_request_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.audit_log
    ADD CONSTRAINT audit_log_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.channel_binding
    ADD CONSTRAINT channel_binding_employee_id_channel_id_key UNIQUE (employee_id, channel_id);

ALTER TABLE ONLY cp.channel_binding
    ADD CONSTRAINT channel_binding_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.employee
    ADD CONSTRAINT employee_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.employee_version
    ADD CONSTRAINT employee_version_employee_id_version_key UNIQUE (employee_id, version);

ALTER TABLE ONLY cp.employee_version
    ADD CONSTRAINT employee_version_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.im_notify_config
    ADD CONSTRAINT im_notify_config_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.im_notify_config
    ADD CONSTRAINT im_notify_config_tenant_id_channel_id_chat_id_key UNIQUE (tenant_id, channel_id, chat_id);

ALTER TABLE ONLY cp.knowledge_chunk
    ADD CONSTRAINT knowledge_chunk_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.knowledge_chunk
    ADD CONSTRAINT knowledge_chunk_source_id_ord_key UNIQUE (source_id, ord);

ALTER TABLE ONLY cp.knowledge_source
    ADD CONSTRAINT knowledge_source_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.knowledge_source
    ADD CONSTRAINT knowledge_source_tenant_id_provider_target_key UNIQUE (tenant_id, provider, target);

ALTER TABLE ONLY cp.member_favorite
    ADD CONSTRAINT member_favorite_pkey PRIMARY KEY (tenant_id, member_id, employee_id);

ALTER TABLE ONLY cp.member
    ADD CONSTRAINT member_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.member_role
    ADD CONSTRAINT member_role_pkey PRIMARY KEY (tenant_id, member_id, role_id);

ALTER TABLE ONLY cp.member
    ADD CONSTRAINT member_tenant_id_email_key UNIQUE (tenant_id, email);

ALTER TABLE ONLY cp.model_provider
    ADD CONSTRAINT model_provider_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.model_route
    ADD CONSTRAINT model_route_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.model_route
    ADD CONSTRAINT model_route_tenant_id_name_key UNIQUE (tenant_id, name);

ALTER TABLE ONLY cp.resource_acl
    ADD CONSTRAINT resource_acl_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.resource_acl
    ADD CONSTRAINT resource_acl_tenant_id_resource_type_resource_id_subject_ty_key UNIQUE (tenant_id, resource_type, resource_id, subject_type, subject_id, effect);

ALTER TABLE ONLY cp.role
    ADD CONSTRAINT role_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.role
    ADD CONSTRAINT role_tenant_id_name_key UNIQUE (tenant_id, name);

ALTER TABLE ONLY cp.team
    ADD CONSTRAINT team_pkey PRIMARY KEY (id);

ALTER TABLE ONLY cp.team
    ADD CONSTRAINT team_tenant_id_name_key UNIQUE (tenant_id, name);

CREATE INDEX approval_request_tenant_id_status_created_at_idx ON cp.approval_request USING btree (tenant_id, status, created_at DESC);

CREATE INDEX employee_tenant_id_status_idx ON cp.employee USING btree (tenant_id, status);

CREATE INDEX employee_tenant_name_idx ON cp.employee USING btree (tenant_id, name);

CREATE UNIQUE INDEX employee_tenant_owner_name_uidx ON cp.employee USING btree (tenant_id, owner_id, name);

CREATE INDEX idx_cp_approval_assignee ON cp.approval_request USING btree (tenant_id, assignee_id, status, created_at DESC);

-- 同一申请人对同一目标的同类申请，只允许存在一条 pending：
-- 应用层的 hasPendingDuplicate 是 check-then-act，并发连点会各建一条，批一次就执行两遍副作用。
CREATE UNIQUE INDEX approval_request_pending_uniq ON cp.approval_request
  USING btree (tenant_id, applicant_id, kind, target_id) WHERE status = 'pending';

CREATE INDEX idx_cp_favorite_employee ON cp.member_favorite USING btree (tenant_id, employee_id);

CREATE INDEX idx_cp_knowledge_chunk_hnsw ON cp.knowledge_chunk USING hnsw (embedding ext.vector_cosine_ops);

CREATE INDEX idx_cp_knowledge_chunk_source ON cp.knowledge_chunk USING btree (tenant_id, source_id);

CREATE INDEX idx_cp_knowledge_chunk_tsv ON cp.knowledge_chunk USING gin (content_tsv);

CREATE INDEX idx_cp_knowledge_source_tenant ON cp.knowledge_source USING btree (tenant_id, created_at DESC);

CREATE INDEX idx_cp_member_manager ON cp.member USING btree (tenant_id, manager_id) WHERE (manager_id IS NOT NULL);

CREATE INDEX idx_cp_member_team ON cp.member USING btree (tenant_id, team_name);

CREATE INDEX idx_cp_model_route_owner ON cp.model_route USING btree (tenant_id, owner_id) WHERE (owner_id IS NOT NULL);

CREATE INDEX idx_cp_team_tenant ON cp.team USING btree (tenant_id, name);

CREATE INDEX resource_acl_tenant_id_resource_type_subject_type_subject_i_idx ON cp.resource_acl USING btree (tenant_id, resource_type, subject_type, subject_id);

ALTER TABLE ONLY cp.approval_request
    ADD CONSTRAINT approval_request_assignee_id_fkey FOREIGN KEY (assignee_id) REFERENCES cp.member(id) ON DELETE SET NULL;

ALTER TABLE ONLY cp.employee
    ADD CONSTRAINT employee_team_leader_id_fkey FOREIGN KEY (team_leader_id) REFERENCES cp.member(id) ON DELETE SET NULL;

ALTER TABLE ONLY cp.knowledge_chunk
    ADD CONSTRAINT knowledge_chunk_source_id_fkey FOREIGN KEY (source_id) REFERENCES cp.knowledge_source(id) ON DELETE CASCADE;

ALTER TABLE ONLY cp.member_favorite
    ADD CONSTRAINT member_favorite_employee_id_fkey FOREIGN KEY (employee_id) REFERENCES cp.employee(id) ON DELETE CASCADE;

ALTER TABLE ONLY cp.member_favorite
    ADD CONSTRAINT member_favorite_member_id_fkey FOREIGN KEY (member_id) REFERENCES cp.member(id) ON DELETE CASCADE;

ALTER TABLE ONLY cp.member
    ADD CONSTRAINT member_manager_id_fkey FOREIGN KEY (manager_id) REFERENCES cp.member(id) ON DELETE SET NULL;

ALTER TABLE ONLY cp.model_route
    ADD CONSTRAINT model_route_owner_id_fkey FOREIGN KEY (owner_id) REFERENCES cp.member(id) ON DELETE CASCADE;

ALTER TABLE ONLY cp.team
    ADD CONSTRAINT team_leader_id_fkey FOREIGN KEY (leader_id) REFERENCES cp.member(id) ON DELETE SET NULL;

-- +goose Down
-- 重建需 make clean 后重新 migrate；这里显式清空本 schema 的业务表。
