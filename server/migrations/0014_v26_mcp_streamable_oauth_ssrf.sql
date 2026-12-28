-- =============================================================================
-- Fairy V2.6: MCP Streamable HTTP Only + Dynamic OAuth Connector Apps + Per-Record SSRF
-- 严格零新增 PG 扩展，100% 幂等
-- =============================================================================

-- -----------------------------------------------------------------------------
-- Part 1: mcp_servers 移除 Legacy SSE + 新增 allow_private_ip
-- -----------------------------------------------------------------------------
ALTER TABLE mcp_servers
    ADD COLUMN IF NOT EXISTS allow_private_ip BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE mcp_servers
SET transport  = 'streamable_http',
    is_enabled = FALSE,
    last_error = '已移除 SSE 连接方式，请确认服务端支持 Streamable HTTP 后重新测试并启用',
    updated_at = now()
WHERE transport = 'sse';

ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS mcp_servers_transport_check;
ALTER TABLE mcp_servers
    ADD CONSTRAINT mcp_servers_transport_check CHECK (transport = 'streamable_http');

-- -----------------------------------------------------------------------------
-- Part 2: 清理 V2.2 硬编码精选连接器遗留表结构（幂等探测）
-- -----------------------------------------------------------------------------
DO $$
BEGIN
    -- 仅当仍为 V2.2 旧 schema（user_oauth_connections 含 connector_key 列）时清理重建
    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'user_oauth_connections'
          AND column_name = 'connector_key'
    ) THEN
        DROP TABLE IF EXISTS oauth_states CASCADE;
        DROP TABLE IF EXISTS user_oauth_connections CASCADE;
    END IF;

    DROP TABLE IF EXISTS oauth_apps CASCADE;
END $$;

-- 清理旧硬编码连接器的 Bot 覆盖开关，避免孤儿记录
DELETE FROM bot_connector_overrides
WHERE source_key IN (
    'oauth:google_calendar',
    'oauth:google_gmail',
    'oauth:google_all',
    'oauth:notion',
    'oauth:github'
);

-- 将旧硬编码连接器残留的 pending 写确认卡片安全置为 canceled（保留历史终态审计记录）
UPDATE tool_approvals
SET status        = 'canceled',
    error_message = '旧版内置连接器已下线，该待确认操作已自动取消',
    decided_at    = COALESCE(decided_at, now()),
    updated_at    = now()
WHERE status = 'pending'
  AND source_key IN (
      'oauth:google_calendar',
      'oauth:google_gmail',
      'oauth:google_all',
      'oauth:notion',
      'oauth:github'
  );

-- -----------------------------------------------------------------------------
-- Part 3: 新建管理员动态 OAuth 连接器应用表 oauth_connector_apps
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS oauth_connector_apps (
    id                             UUID        PRIMARY KEY,
    name                           TEXT        NOT NULL,
    description                    TEXT        NOT NULL DEFAULT '',
    icon                           TEXT        NOT NULL DEFAULT 'spark',
    color                          TEXT        NOT NULL DEFAULT 'emerald',
    mcp_endpoint_url               TEXT        NOT NULL,
    allow_private_ip               BOOLEAN     NOT NULL DEFAULT FALSE,
    config_mode                    TEXT        NOT NULL DEFAULT 'auto'
                                               CHECK (config_mode IN ('auto', 'manual')),

    -- 管理员手动配置（auto 模式下可仅选填 Client ID / Secret；manual 模式下必填 auth/token/client_id）
    manual_client_id               TEXT        NOT NULL DEFAULT '',
    manual_client_secret_enc       TEXT        NOT NULL DEFAULT '',
    manual_auth_endpoint           TEXT        NOT NULL DEFAULT '',
    manual_token_endpoint          TEXT        NOT NULL DEFAULT '',
    manual_scopes                  TEXT[]      NOT NULL DEFAULT '{}',

    -- 动态客户端注册（RFC 7591 DCR）缓存凭据
    dcr_client_id                  TEXT        NOT NULL DEFAULT '',
    dcr_client_secret_enc          TEXT        NOT NULL DEFAULT '',
    dcr_client_auth_method         TEXT        NOT NULL DEFAULT '',
    dcr_redirect_uri               TEXT        NOT NULL DEFAULT '',
    dcr_registered_at              TIMESTAMPTZ NULL,
    dcr_secret_expires_at          TIMESTAMPTZ NULL,

    -- 自动发现缓存元数据（RFC 9728 PRM + RFC 8414 / OIDC AS）
    resolved_resource_url          TEXT        NOT NULL DEFAULT '',
    resolved_issuer                TEXT        NOT NULL DEFAULT '',
    resolved_auth_endpoint         TEXT        NOT NULL DEFAULT '',
    resolved_token_endpoint        TEXT        NOT NULL DEFAULT '',
    resolved_registration_endpoint TEXT        NOT NULL DEFAULT '',
    resolved_scopes                TEXT[]      NOT NULL DEFAULT '{}',
    resolved_auth_methods          TEXT[]      NOT NULL DEFAULT '{}',
    metadata_refreshed_at          TIMESTAMPTZ NULL,

    -- 治理与安全控制
    force_read_only                BOOLEAN     NOT NULL DEFAULT FALSE,
    is_enabled                     BOOLEAN     NOT NULL DEFAULT TRUE,
    sort_order                     INT         NOT NULL DEFAULT 0,
    last_test_status               TEXT        NOT NULL DEFAULT ''
                                               CHECK (last_test_status IN ('', 'ok', 'failed')),
    last_test_error                TEXT        NOT NULL DEFAULT '',
    last_tested_at                 TIMESTAMPTZ NULL,

    created_by                     UUID        NULL REFERENCES users(id) ON DELETE SET NULL,
    updated_by                     UUID        NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at                     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                     TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE oauth_connector_apps
    ADD COLUMN IF NOT EXISTS resolved_issuer TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_oauth_connector_apps_enabled_sort
    ON oauth_connector_apps (is_enabled, sort_order, created_at);

-- -----------------------------------------------------------------------------
-- Part 4: 重建每用户 OAuth 连接与每用户独立工具快照表 user_oauth_connections
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS user_oauth_connections (
    id                    UUID        PRIMARY KEY,
    user_id               UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    app_id                UUID        NOT NULL REFERENCES oauth_connector_apps(id) ON DELETE CASCADE,
    status                TEXT        NOT NULL DEFAULT 'connected'
                                      CHECK (status IN ('connected', 'needs_reauth', 'error')),
    account_label         TEXT        NOT NULL DEFAULT '',
    access_token_enc      TEXT        NOT NULL,
    refresh_token_enc     TEXT        NOT NULL DEFAULT '',
    token_type            TEXT        NOT NULL DEFAULT 'Bearer',
    scopes                TEXT[]      NOT NULL DEFAULT '{}',
    token_expires_at      TIMESTAMPTZ NULL,

    -- 每用户独立 MCP tools/list 快照（单连接上限 64 条，严格隔离用户权限差异）
    discovered_tools_json JSONB       NOT NULL DEFAULT '[]'::jsonb,
    tool_count            INT         NOT NULL DEFAULT 0,
    tools_truncated       BOOLEAN     NOT NULL DEFAULT FALSE,
    last_synced_at        TIMESTAMPTZ NULL,
    last_error            TEXT        NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, app_id)
);

CREATE INDEX IF NOT EXISTS idx_user_oauth_connections_user
    ON user_oauth_connections (user_id, updated_at DESC);

CREATE INDEX IF NOT EXISTS idx_user_oauth_connections_app
    ON user_oauth_connections (app_id);

-- -----------------------------------------------------------------------------
-- Part 5: 重建一次性 OAuth 2.1 状态与 PKCE 快照表 oauth_states（15 分钟 TTL + nonce 绑定）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS oauth_states (
    state_hash         TEXT        PRIMARY KEY,
    user_id            UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    app_id             UUID        NOT NULL REFERENCES oauth_connector_apps(id) ON DELETE CASCADE,
    redirect_uri       TEXT        NOT NULL,
    resource_url       TEXT        NOT NULL DEFAULT '',
    expected_issuer    TEXT        NOT NULL DEFAULT '',
    token_endpoint     TEXT        NOT NULL,
    client_id          TEXT        NOT NULL,
    client_secret_enc  TEXT        NOT NULL DEFAULT '',
    client_auth_method TEXT        NOT NULL DEFAULT 'none',
    code_verifier_enc  TEXT        NOT NULL,
    nonce              TEXT        NOT NULL DEFAULT '',
    scopes             TEXT[]      NOT NULL DEFAULT '{}',
    expires_at         TIMESTAMPTZ NOT NULL,
    consumed_at        TIMESTAMPTZ NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE oauth_states
    ADD COLUMN IF NOT EXISTS expected_issuer TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_oauth_states_expires_at
    ON oauth_states (expires_at);
