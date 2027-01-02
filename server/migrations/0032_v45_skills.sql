-- 0032_v45_skills.sql
-- Fairy V4.5 Phase 1: Cloud-native Global & Per-Bot Skills System (skills + skill_assets)
-- and 'skill' sync_events entity type.
-- Strictly incremental, transaction-safe, current_schema()-safe,
-- and without non-IMMUTABLE index predicates.

-- 1. Unified Global & Per-Bot Skills table
CREATE TABLE IF NOT EXISTS skills (
    id                UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    scope             TEXT        NOT NULL
        CHECK (scope IN ('global', 'bot')),
    owner_user_id     UUID        NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id            UUID        NULL REFERENCES bots(id) ON DELETE CASCADE,
    slug              TEXT        NOT NULL
        CHECK (slug ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    name              TEXT        NOT NULL
        CHECK (char_length(name) BETWEEN 1 AND 128),
    description       TEXT        NOT NULL
        CHECK (char_length(description) BETWEEN 10 AND 1024),
    content           TEXT        NOT NULL
        CHECK (char_length(content) BETWEEN 1 AND 60000),
    frontmatter_meta  JSONB       NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(frontmatter_meta) = 'object'),
    files_json        JSONB       NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(files_json) = 'array'),
    is_enabled        BOOLEAN     NOT NULL DEFAULT TRUE,
    sort_order        INT         NOT NULL DEFAULT 0,
    version           INT         NOT NULL DEFAULT 1
        CHECK (version >= 1),
    created_by        TEXT        NOT NULL DEFAULT 'ui'
        CHECK (created_by IN ('admin', 'ui', 'chat', 'import')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT chk_skills_scope_owner CHECK (
        (scope = 'global' AND owner_user_id IS NULL AND bot_id IS NULL) OR
        (scope = 'bot'    AND owner_user_id IS NOT NULL AND bot_id IS NOT NULL)
    )
);

-- Unique slug within global scope
CREATE UNIQUE INDEX IF NOT EXISTS uq_skills_global_slug
    ON skills (slug)
    WHERE scope = 'global';

-- Unique slug within each individual Bot
CREATE UNIQUE INDEX IF NOT EXISTS uq_skills_bot_slug
    ON skills (bot_id, slug)
    WHERE scope = 'bot';

-- Fast L1 index & Admin list query for global skills
CREATE INDEX IF NOT EXISTS idx_skills_global_enabled_order
    ON skills (is_enabled, sort_order ASC, slug ASC)
    WHERE scope = 'global';

-- Fast L1 index & Bot Settings list query for per-Bot skills
CREATE INDEX IF NOT EXISTS idx_skills_bot_owner_order
    ON skills (owner_user_id, bot_id, is_enabled, sort_order ASC, slug ASC)
    WHERE scope = 'bot';

-- 2. Self-contained binary template assets (assets/* <= 5 MiB each, max 5 per skill in service layer)
CREATE TABLE IF NOT EXISTS skill_assets (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    skill_id    UUID        NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    path        TEXT        NOT NULL
        CHECK (char_length(path) BETWEEN 1 AND 180),
    filename    TEXT        NOT NULL
        CHECK (char_length(filename) BETWEEN 1 AND 128),
    mime_type   TEXT        NOT NULL,
    size_bytes  INT         NOT NULL
        CHECK (size_bytes > 0 AND size_bytes <= 5242880),
    sha256      TEXT        NOT NULL
        CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    data        BYTEA       NOT NULL
        CHECK (octet_length(data) = size_bytes),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_skill_assets_skill_path UNIQUE (skill_id, path)
);

CREATE INDEX IF NOT EXISTS idx_skill_assets_skill_id
    ON skill_assets (skill_id);

-- 3. Extend sync_events_entity_type_check (preserving all 13 existing types from 0031 + 'skill')
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        WHERE c.conname = 'sync_events_entity_type_check'
          AND t.relname = 'sync_events'
          AND c.connamespace = current_schema()::regnamespace
    ) THEN
        ALTER TABLE sync_events DROP CONSTRAINT sync_events_entity_type_check;
    END IF;

    ALTER TABLE sync_events
        ADD CONSTRAINT sync_events_entity_type_check
        CHECK (entity_type IN (
            'bot', 'bot_section', 'message', 'memory', 'blocklist',
            'user_state', 'connection', 'approval', 'question',
            'schedule', 'scheduled_send', 'email_automation', 'browser_handoff',
            'skill'
        ));
END $$;
