-- Fairy V2.2: OAuth Apps, User OAuth Connections, Global/Personal Remote MCP Servers,
-- Per-Bot Connector Overrides, and Persistent Write-Tool Approval State Machine.
-- Strictly zero new superuser extensions; fully idempotent for safe replay.

-- 1. Admin-configured OAuth applications (google | notion | github).
CREATE TABLE IF NOT EXISTS oauth_apps (
    provider TEXT PRIMARY KEY CHECK (provider IN ('google', 'notion', 'github')),
    client_id TEXT NOT NULL DEFAULT '',
    client_secret_enc TEXT NOT NULL DEFAULT '', -- enc:v1: AES-256-GCM ciphertext
    is_enabled BOOLEAN NOT NULL DEFAULT false,
    updated_by UUID NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 2. Single-use OAuth state + PKCE verifier (TTL 10 minutes).
CREATE TABLE IF NOT EXISTS oauth_states (
    state_hash TEXT PRIMARY KEY, -- hex(SHA-256(state))
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,      -- google | notion | github | mcp
    connector_keys TEXT[] NOT NULL DEFAULT '{}', -- e.g. ['google_calendar'] or ['google_calendar','google_gmail']
    mcp_server_id UUID NULL,     -- set when completing OAuth for a personal remote MCP
    code_verifier_enc TEXT NOT NULL DEFAULT '', -- enc:v1: PKCE verifier
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_oauth_states_expires ON oauth_states (expires_at);

-- 3. Per-user encrypted OAuth bindings.
CREATE TABLE IF NOT EXISTS user_oauth_connections (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('google', 'notion', 'github')),
    connector_key TEXT NOT NULL CHECK (connector_key IN ('google_calendar', 'google_gmail', 'notion', 'github')),
    account_label TEXT NOT NULL DEFAULT '', -- e.g. alice@gmail.com / workspace / @octocat
    scopes TEXT[] NOT NULL DEFAULT '{}',
    access_token_enc TEXT NOT NULL,  -- enc:v1:
    refresh_token_enc TEXT NOT NULL DEFAULT '', -- enc:v1:
    token_expires_at TIMESTAMPTZ NULL,
    status TEXT NOT NULL DEFAULT 'connected' CHECK (status IN ('connected', 'needs_reauth', 'disconnected')),
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_user_oauth_connector UNIQUE (user_id, connector_key)
);

CREATE INDEX IF NOT EXISTS idx_user_oauth_user ON user_oauth_connections (user_id, status);

-- 4. Remote MCP servers (admin global shared + user personal).
CREATE TABLE IF NOT EXISTS mcp_servers (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    scope TEXT NOT NULL CHECK (scope IN ('global', 'user')),
    owner_user_id UUID NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    endpoint_url TEXT NOT NULL,
    transport TEXT NOT NULL DEFAULT 'streamable_http' CHECK (transport IN ('streamable_http', 'sse')),
    auth_type TEXT NOT NULL DEFAULT 'none' CHECK (auth_type IN ('none', 'bearer', 'api_key', 'custom_headers', 'oauth')),
    auth_header_name TEXT NOT NULL DEFAULT '', -- used when auth_type='api_key'
    auth_secret_enc TEXT NOT NULL DEFAULT '',  -- enc:v1: token/api_key/JSON headers/OAuth token bundle
    force_read_only BOOLEAN NOT NULL DEFAULT false, -- only honored when scope='global'
    is_enabled BOOLEAN NOT NULL DEFAULT true,
    discovered_tools_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    tool_count INT NOT NULL DEFAULT 0,
    last_synced_at TIMESTAMPTZ NULL,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT chk_mcp_scope_owner CHECK (
        (scope = 'global' AND owner_user_id IS NULL) OR
        (scope = 'user' AND owner_user_id IS NOT NULL AND force_read_only = false)
    )
);

CREATE INDEX IF NOT EXISTS idx_mcp_servers_scope_owner ON mcp_servers (scope, owner_user_id, is_enabled);

-- 5. Per-user opt-out toggle for global shared MCP servers (default enabled when absent).
CREATE TABLE IF NOT EXISTS user_mcp_preferences (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    mcp_server_id UUID NOT NULL REFERENCES mcp_servers(id) ON DELETE CASCADE,
    is_enabled BOOLEAN NOT NULL DEFAULT true,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, mcp_server_id)
);

-- 6. Sparse per-bot connector overrides (default all connected sources enabled when absent).
CREATE TABLE IF NOT EXISTS bot_connector_overrides (
    bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_key TEXT NOT NULL, -- 'oauth:google_calendar' | 'oauth:google_gmail' | 'oauth:notion' | 'oauth:github' | 'mcp:<uuid>'
    is_enabled BOOLEAN NOT NULL DEFAULT true,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (bot_id, source_key)
);

CREATE INDEX IF NOT EXISTS idx_bot_connector_overrides_user_bot ON bot_connector_overrides (user_id, bot_id);

-- 7. Persistent write-tool approval cards & idempotent execution state machine.
CREATE TABLE IF NOT EXISTS tool_approvals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    operation_id UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(), -- idempotency key sent to external APIs where supported
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    message_id UUID NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    run_id UUID NULL,
    source TEXT NOT NULL DEFAULT 'chat' CHECK (source IN ('chat', 'scheduled')),
    source_key TEXT NOT NULL,          -- e.g. 'oauth:google_calendar' or 'mcp:<uuid>'
    service_label TEXT NOT NULL,       -- e.g. 'Google 日历'
    tool_call_id TEXT NOT NULL,
    tool_name TEXT NOT NULL,
    human_title TEXT NOT NULL,         -- e.g. '在 Google 日历创建日程'
    human_fields JSONB NOT NULL DEFAULT '[]'::jsonb, -- [{label, value, expandable}]
    risk_level TEXT NOT NULL DEFAULT 'write' CHECK (risk_level IN ('write', 'destructive')),
    arguments_enc TEXT NOT NULL,       -- enc:v1: raw tool arguments JSON (never exposed verbatim to user UI)
    continuation_state_enc TEXT NOT NULL DEFAULT '', -- enc:v1: serialized TurnExecutor resume snapshot
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'executing', 'succeeded', 'failed', 'canceled', 'expired')),
    result_summary TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    decided_by_session_id UUID NULL,
    decided_at TIMESTAMPTZ NULL,
    expires_at TIMESTAMPTZ NOT NULL,   -- +15m for chat, +2h for scheduled
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_tool_approvals_user_bot_msg ON tool_approvals (user_id, bot_id, message_id, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_tool_approvals_pending_expire ON tool_approvals (status, expires_at ASC) WHERE status = 'pending';

-- 8. Default personal MCP policy in system_settings.
INSERT INTO system_settings (key, value_json)
VALUES ('personal_mcp_policy', '{"allow_personal_mcp":true,"max_per_user":10}'::jsonb)
ON CONFLICT (key) DO NOTHING;

-- 9. Extend messages.status, sync_events.entity_type, and bg_jobs.kind constraints.
ALTER TABLE messages
    DROP CONSTRAINT IF EXISTS messages_status_check;

ALTER TABLE messages
    ADD CONSTRAINT messages_status_check
    CHECK (status IN ('streaming', 'awaiting_approval', 'completed', 'stopped', 'failed', 'superseded'));

ALTER TABLE sync_events
    DROP CONSTRAINT IF EXISTS sync_events_entity_type_check;

ALTER TABLE sync_events
    ADD CONSTRAINT sync_events_entity_type_check
    CHECK (entity_type IN ('bot', 'bot_section', 'message', 'memory', 'blocklist', 'user_state', 'connection', 'approval'));

ALTER TABLE bg_jobs
    DROP CONSTRAINT IF EXISTS bg_jobs_kind_check;

ALTER TABLE bg_jobs
    ADD CONSTRAINT bg_jobs_kind_check
    CHECK (kind IN ('memory_extract', 'topic_compact', 'memory_embed', 'ttl_sweep', 'attachment_gc', 'approval_expire'));
