-- 0026_v30_mobile_foundation.sql
-- Fairy V3.0 M1: Mobile push token registry & OAuth mobile callback return columns.
-- Zero new extensions, transaction-safe indexes, 100% idempotent.

CREATE TABLE IF NOT EXISTS user_push_tokens (
    id                  UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    session_id          UUID        NOT NULL REFERENCES user_sessions(id) ON DELETE CASCADE,
    device_id           TEXT        NOT NULL DEFAULT '',
    platform            TEXT        NOT NULL CHECK (platform IN ('ios', 'android')),
    environment         TEXT        NOT NULL DEFAULT 'production' CHECK (environment IN ('sandbox', 'production')),
    push_token          TEXT        NOT NULL,
    bundle_id           TEXT        NOT NULL DEFAULT '',
    quiet_hours_enabled BOOLEAN     NOT NULL DEFAULT FALSE,
    quiet_start_hour    SMALLINT    NOT NULL DEFAULT 23 CHECK (quiet_start_hour BETWEEN 0 AND 23),
    quiet_end_hour      SMALLINT    NOT NULL DEFAULT 8  CHECK (quiet_end_hour BETWEEN 0 AND 23),
    timezone            TEXT        NOT NULL DEFAULT 'UTC',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_user_push_tokens_platform_token UNIQUE (platform, push_token)
);

CREATE INDEX IF NOT EXISTS idx_user_push_tokens_user_id
    ON user_push_tokens (user_id);

CREATE INDEX IF NOT EXISTS idx_user_push_tokens_session_id
    ON user_push_tokens (session_id);

ALTER TABLE oauth_states
    ADD COLUMN IF NOT EXISTS client_platform TEXT NOT NULL DEFAULT '';

ALTER TABLE oauth_states
    ADD COLUMN IF NOT EXISTS mobile_redirect_uri TEXT NOT NULL DEFAULT '';
