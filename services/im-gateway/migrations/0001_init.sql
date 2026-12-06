-- +goose Up
-- im-gateway 干净初始化（从历史迁移 squash；只含保留表与列）。
-- 生成方式：旧迁移全量应用 → 删除废弃表/列 → pg_dump --schema-only → 去版本表。

CREATE TABLE im.binding (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    channel_id uuid NOT NULL,
    provider_user_id text NOT NULL,
    member_id uuid NOT NULL,
    display_name text,
    synced_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.channel (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    provider text NOT NULL,
    provider_tenant_id text NOT NULL,
    credentials_enc bytea NOT NULL,
    webhook_id text NOT NULL,
    status text DEFAULT 'active'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.chat_group (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    channel_id uuid NOT NULL,
    chat_id text NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    require_mention boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.chat_session (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    channel_id uuid NOT NULL,
    chat_id text NOT NULL,
    thread_id text DEFAULT ''::text NOT NULL,
    employee_id uuid,
    conversation_id uuid,
    last_seq bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.dedup (
    channel_id uuid NOT NULL,
    provider_event_id text NOT NULL,
    received_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.delivery_dedup (
    run_id uuid NOT NULL,
    seq bigint NOT NULL,
    delivered_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.group_dept_binding (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    channel_id uuid NOT NULL,
    chat_id text NOT NULL,
    team_name text NOT NULL,
    updated_by uuid,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.message_ref (
    id uuid NOT NULL,
    channel_id uuid NOT NULL,
    chat_id text NOT NULL,
    thread_id text DEFAULT ''::text NOT NULL,
    provider_message_id text NOT NULL,
    run_id uuid,
    card_id text,
    kind text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE im.run_route (
    run_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    channel_id uuid NOT NULL,
    provider text NOT NULL,
    chat_id text NOT NULL,
    thread_id text DEFAULT ''::text NOT NULL,
    provider_event_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    member_id uuid,
    restricted boolean DEFAULT false NOT NULL
);

ALTER TABLE ONLY im.binding
    ADD CONSTRAINT binding_channel_id_provider_user_id_key UNIQUE (channel_id, provider_user_id);

ALTER TABLE ONLY im.binding
    ADD CONSTRAINT binding_pkey PRIMARY KEY (id);

ALTER TABLE ONLY im.channel
    ADD CONSTRAINT channel_pkey PRIMARY KEY (id);

ALTER TABLE ONLY im.channel
    ADD CONSTRAINT channel_tenant_id_provider_provider_tenant_id_key UNIQUE (tenant_id, provider, provider_tenant_id);

ALTER TABLE ONLY im.channel
    ADD CONSTRAINT channel_webhook_id_key UNIQUE (webhook_id);

ALTER TABLE ONLY im.chat_group
    ADD CONSTRAINT chat_group_channel_id_chat_id_key UNIQUE (channel_id, chat_id);

ALTER TABLE ONLY im.chat_group
    ADD CONSTRAINT chat_group_pkey PRIMARY KEY (id);

ALTER TABLE ONLY im.chat_session
    ADD CONSTRAINT chat_session_channel_id_chat_id_thread_id_key UNIQUE (channel_id, chat_id, thread_id);

ALTER TABLE ONLY im.chat_session
    ADD CONSTRAINT chat_session_pkey PRIMARY KEY (id);

ALTER TABLE ONLY im.dedup
    ADD CONSTRAINT dedup_pkey PRIMARY KEY (channel_id, provider_event_id);

ALTER TABLE ONLY im.delivery_dedup
    ADD CONSTRAINT delivery_dedup_pkey PRIMARY KEY (run_id, seq);

ALTER TABLE ONLY im.group_dept_binding
    ADD CONSTRAINT group_dept_binding_pkey PRIMARY KEY (id);

ALTER TABLE ONLY im.group_dept_binding
    ADD CONSTRAINT group_dept_binding_tenant_id_channel_id_chat_id_key UNIQUE (tenant_id, channel_id, chat_id);

ALTER TABLE ONLY im.message_ref
    ADD CONSTRAINT message_ref_channel_id_provider_message_id_key UNIQUE (channel_id, provider_message_id);

ALTER TABLE ONLY im.message_ref
    ADD CONSTRAINT message_ref_pkey PRIMARY KEY (id);

ALTER TABLE ONLY im.run_route
    ADD CONSTRAINT run_route_pkey PRIMARY KEY (run_id);

CREATE INDEX idx_im_binding_member ON im.binding USING btree (tenant_id, channel_id, member_id) WHERE (revoked_at IS NULL);

CREATE INDEX idx_im_run_route_member ON im.run_route USING btree (tenant_id, member_id) WHERE (member_id IS NOT NULL);

ALTER TABLE ONLY im.binding
    ADD CONSTRAINT binding_channel_id_fkey FOREIGN KEY (channel_id) REFERENCES im.channel(id);

ALTER TABLE ONLY im.chat_group
    ADD CONSTRAINT chat_group_channel_id_fkey FOREIGN KEY (channel_id) REFERENCES im.channel(id) ON DELETE CASCADE;

ALTER TABLE ONLY im.group_dept_binding
    ADD CONSTRAINT group_dept_binding_channel_id_fkey FOREIGN KEY (channel_id) REFERENCES im.channel(id) ON DELETE CASCADE;

ALTER TABLE ONLY im.run_route
    ADD CONSTRAINT run_route_channel_id_fkey FOREIGN KEY (channel_id) REFERENCES im.channel(id);

-- +goose Down
-- 重建需 make clean 后重新 migrate；这里显式清空本 schema 的业务表。
