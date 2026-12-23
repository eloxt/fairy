-- Fairy V1 Complete Schema (Idempotent)
-- Covers all 14 tables defined in docs/arch/v1.md Section 3.

CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS citext;
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS vector;

-- 1. users
CREATE TABLE IF NOT EXISTS users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email CITEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    nickname TEXT NOT NULL DEFAULT '',
    signup_note TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('owner', 'admin', 'user')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'active', 'rejected', 'disabled')),
    token_version INT NOT NULL DEFAULT 1,
    reviewed_by UUID NULL REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_users_status_created_at ON users (status, created_at DESC);

-- 2. user_sessions
CREATE TABLE IF NOT EXISTS user_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    refresh_token_hash TEXT NOT NULL UNIQUE,
    device_id TEXT NOT NULL DEFAULT '',
    platform TEXT NOT NULL DEFAULT 'unknown' CHECK (platform IN ('macos', 'windows', 'linux', 'ios', 'android', 'web', 'unknown')),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ NULL,
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_user_sessions_user_active ON user_sessions (user_id, revoked_at) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_user_sessions_expires_at ON user_sessions (expires_at);

-- 3. password_reset_codes
CREATE TABLE IF NOT EXISTS password_reset_codes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    created_by_admin_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_password_reset_codes_user_lookup ON password_reset_codes (user_id, expires_at DESC) WHERE used_at IS NULL;

-- 4. models
CREATE TABLE IF NOT EXISTS models (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    provider TEXT NOT NULL CHECK (provider IN ('anthropic', 'openai_compat', 'gemini', 'embedding')),
    provider_model_id TEXT NOT NULL,
    base_url TEXT NULL,
    api_key_ref TEXT NOT NULL DEFAULT '',
    display_name TEXT NOT NULL,
    supports_tools BOOLEAN NOT NULL DEFAULT true,
    supports_caching BOOLEAN NOT NULL DEFAULT false,
    context_window INT NOT NULL DEFAULT 128000 CHECK (context_window > 0),
    max_output_tokens INT NOT NULL DEFAULT 8192 CHECK (max_output_tokens > 0),
    price_input_micros BIGINT NOT NULL DEFAULT 0 CHECK (price_input_micros >= 0),
    price_cache_write_micros BIGINT NOT NULL DEFAULT 0 CHECK (price_cache_write_micros >= 0),
    price_cache_read_micros BIGINT NOT NULL DEFAULT 0 CHECK (price_cache_read_micros >= 0),
    price_output_micros BIGINT NOT NULL DEFAULT 0 CHECK (price_output_micros >= 0),
    is_default BOOLEAN NOT NULL DEFAULT false,
    is_enabled BOOLEAN NOT NULL DEFAULT true,
    sort_order INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_models_single_default ON models (is_default) WHERE is_default = true;
CREATE INDEX IF NOT EXISTS idx_models_enabled_sort ON models (is_enabled, sort_order ASC, created_at ASC);

-- 5. system_settings
CREATE TABLE IF NOT EXISTS system_settings (
    key TEXT PRIMARY KEY,
    value_json JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO system_settings (key, value_json)
VALUES
    ('usd_to_cny_rate', '7.2'::jsonb),
    ('memory_budget', '{"hot_max_tokens":2500,"hot_max_count":100,"soft_buffer_ratio":0.2}'::jsonb)
ON CONFLICT (key) DO NOTHING;

-- 6. bots
CREATE TABLE IF NOT EXISTS bots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    avatar TEXT NOT NULL DEFAULT '',
    bio TEXT NOT NULL DEFAULT '',
    system_prompt TEXT NOT NULL DEFAULT '',
    model_id UUID NULL REFERENCES models(id) ON DELETE SET NULL,
    auto_memory_enabled BOOLEAN NOT NULL DEFAULT true,
    is_pinned BOOLEAN NOT NULL DEFAULT false,
    is_default BOOLEAN NOT NULL DEFAULT false,
    last_message_seq BIGINT NOT NULL DEFAULT 0,
    last_message_at TIMESTAMPTZ NULL,
    last_message_preview TEXT NOT NULL DEFAULT '',
    last_read_seq BIGINT NOT NULL DEFAULT 0,
    active_run_id UUID NULL,
    deleted_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_user_single_default ON bots (user_id) WHERE is_default = true AND deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_bots_user_list ON bots (user_id, is_pinned DESC, last_message_at DESC NULLS LAST, created_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_bots_name_trgm ON bots USING GIN (name gin_trgm_ops) WHERE deleted_at IS NULL;

-- 7. topic_segments
CREATE TABLE IF NOT EXISTS topic_segments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    start_seq BIGINT NOT NULL,
    end_seq BIGINT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    key_entities TEXT[] NOT NULL DEFAULT '{}',
    embedding vector(1536) NULL,
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_topic_segments_user_bot_status ON topic_segments (user_id, bot_id, status, start_seq DESC);
CREATE INDEX IF NOT EXISTS idx_topic_segments_summary_fts ON topic_segments USING GIN (to_tsvector('simple', summary));
CREATE INDEX IF NOT EXISTS idx_topic_segments_summary_trgm ON topic_segments USING GIN (summary gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_topic_segments_embedding_hnsw ON topic_segments USING hnsw (embedding vector_cosine_ops) WHERE embedding IS NOT NULL;

-- 8. messages
CREATE TABLE IF NOT EXISTS messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    seq BIGINT NOT NULL,
    client_msg_id UUID NULL,
    role TEXT NOT NULL CHECK (role IN ('user', 'assistant')),
    content TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'completed' CHECK (status IN ('streaming', 'completed', 'stopped', 'failed', 'superseded')),
    reply_to_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    parent_user_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    topic_segment_id UUID NULL REFERENCES topic_segments(id) ON DELETE SET NULL,
    recall_meta JSONB NULL,
    memory_events JSONB NULL,
    token_count INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_messages_bot_seq UNIQUE (bot_id, seq),
    CONSTRAINT uq_messages_bot_client_msg_id UNIQUE (bot_id, client_msg_id)
);

CREATE INDEX IF NOT EXISTS idx_messages_user_bot_seq ON messages (user_id, bot_id, seq DESC);
CREATE INDEX IF NOT EXISTS idx_messages_parent_user_msg ON messages (parent_user_message_id) WHERE parent_user_message_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_messages_topic_segment ON messages (topic_segment_id, seq ASC) WHERE topic_segment_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_messages_content_fts ON messages USING GIN (to_tsvector('simple', content));
CREATE INDEX IF NOT EXISTS idx_messages_content_trgm ON messages USING GIN (content gin_trgm_ops);

-- 9. memories
CREATE TABLE IF NOT EXISTS memories (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NULL REFERENCES bots(id) ON DELETE CASCADE,
    tier TEXT NOT NULL DEFAULT 'hot' CHECK (tier IN ('hot', 'cold')),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'expired', 'superseded', 'deleted')),
    content TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('explicit', 'auto', 'manual')),
    source_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    source_quote TEXT NOT NULL DEFAULT '',
    is_pinned BOOLEAN NOT NULL DEFAULT false,
    expires_at TIMESTAMPTZ NULL,
    version INT NOT NULL DEFAULT 1,
    content_hash TEXT NOT NULL DEFAULT '',
    token_estimate INT NOT NULL DEFAULT 0,
    embedding vector(1536) NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_memories_user_scope_tier_status ON memories (user_id, bot_id, tier, status, created_at ASC, id ASC);
CREATE INDEX IF NOT EXISTS idx_memories_expires_at ON memories (expires_at) WHERE expires_at IS NOT NULL AND status = 'active';
CREATE INDEX IF NOT EXISTS idx_memories_content_fts ON memories USING GIN (to_tsvector('simple', content));
CREATE INDEX IF NOT EXISTS idx_memories_content_trgm ON memories USING GIN (content gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_memories_embedding_hnsw ON memories USING hnsw (embedding vector_cosine_ops) WHERE embedding IS NOT NULL;

-- 10. memory_revisions
CREATE TABLE IF NOT EXISTS memory_revisions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    memory_id UUID NULL REFERENCES memories(id) ON DELETE SET NULL,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NULL REFERENCES bots(id) ON DELETE SET NULL,
    action TEXT NOT NULL CHECK (action IN ('create', 'update', 'delete', 'archive', 'restore', 'forget', 'revert')),
    before_snapshot JSONB NULL,
    after_snapshot JSONB NULL,
    blocklist_ids UUID[] NOT NULL DEFAULT '{}',
    actor TEXT NOT NULL CHECK (actor IN ('user', 'assistant_tool', 'async_worker')),
    trigger_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    reverted_by_revision_id UUID NULL REFERENCES memory_revisions(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_memory_revisions_user_scope_time ON memory_revisions (user_id, bot_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_revisions_trigger_msg ON memory_revisions (trigger_message_id) WHERE trigger_message_id IS NOT NULL;

-- 11. memory_blocklist
CREATE TABLE IF NOT EXISTS memory_blocklist (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NULL REFERENCES bots(id) ON DELETE CASCADE,
    intent_text TEXT NOT NULL,
    normalized_keywords TEXT[] NOT NULL DEFAULT '{}',
    embedding vector(1536) NULL,
    source_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    is_active BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_memory_blocklist_user_scope_active ON memory_blocklist (user_id, bot_id, is_active);
CREATE INDEX IF NOT EXISTS idx_memory_blocklist_embedding_hnsw ON memory_blocklist USING hnsw (embedding vector_cosine_ops) WHERE embedding IS NOT NULL;

-- 12. usage_ledger
CREATE TABLE IF NOT EXISTS usage_ledger (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NULL REFERENCES bots(id) ON DELETE SET NULL,
    message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    job_id UUID NULL,
    call_type TEXT NOT NULL CHECK (call_type IN ('chat_main', 'memory_extract', 'context_compact', 'memory_embedding')),
    model_id UUID NULL REFERENCES models(id) ON DELETE SET NULL,
    provider TEXT NOT NULL DEFAULT '',
    model_name TEXT NOT NULL DEFAULT '',
    input_tokens INT NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    cache_write_tokens INT NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
    cache_read_tokens INT NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
    output_tokens INT NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    cost_usd_micros BIGINT NOT NULL DEFAULT 0 CHECK (cost_usd_micros >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_usage_ledger_user_created ON usage_ledger (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_usage_ledger_created_call_type ON usage_ledger (created_at DESC, call_type);
CREATE INDEX IF NOT EXISTS idx_usage_ledger_user_bot_created ON usage_ledger (user_id, bot_id, created_at DESC);

-- 13. sync_events
CREATE TABLE IF NOT EXISTS sync_events (
    change_seq BIGSERIAL PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    entity_type TEXT NOT NULL CHECK (entity_type IN ('bot', 'message', 'memory', 'blocklist', 'user_state')),
    entity_id UUID NOT NULL,
    op TEXT NOT NULL CHECK (op IN ('upsert', 'delete')),
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_sync_events_user_seq ON sync_events (user_id, change_seq ASC);
CREATE INDEX IF NOT EXISTS idx_sync_events_created_at ON sync_events (created_at);

-- 14. bg_jobs
CREATE TABLE IF NOT EXISTS bg_jobs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    kind TEXT NOT NULL CHECK (kind IN ('memory_extract', 'topic_compact', 'memory_embed', 'ttl_sweep')),
    dedupe_key TEXT NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'done', 'failed')),
    run_after TIMESTAMPTZ NOT NULL DEFAULT now(),
    attempts INT NOT NULL DEFAULT 0,
    max_attempts INT NOT NULL DEFAULT 3,
    last_error TEXT NOT NULL DEFAULT '',
    locked_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_bg_jobs_active_dedupe ON bg_jobs (dedupe_key) WHERE status IN ('pending', 'running');
CREATE INDEX IF NOT EXISTS idx_bg_jobs_poll ON bg_jobs (status, run_after ASC) WHERE status = 'pending';
