-- 0031_v44_browser_handoffs.sql
-- Fairy V4.4 Phase 1: Browser human-in-the-loop handoffs, awaiting_browser_human message status,
-- and browser_handoff sync entity type.
-- Strictly incremental, transaction-safe, current_schema()-safe,
-- and without non-IMMUTABLE index predicates.

-- 1. Human-in-the-loop browser handoff state (login / captcha / payment / confirm / other)
CREATE TABLE IF NOT EXISTS browser_handoffs (
    id                      UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id                 UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id                  UUID        NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    message_id              UUID        NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    run_id                  UUID        NULL,
    resume_run_id           UUID        NULL,
    tool_call_id            TEXT        NOT NULL,
    client_instance_id      TEXT        NOT NULL DEFAULT '',
    device_name             TEXT        NOT NULL DEFAULT '',
    kind                    TEXT        NOT NULL
        CHECK (kind IN ('login', 'captcha', 'payment', 'confirm', 'other')),
    reason                  TEXT        NOT NULL,
    url_at_pause            TEXT        NOT NULL DEFAULT '',
    tab_id                  TEXT        NOT NULL DEFAULT '',
    session_epoch           INT         NOT NULL DEFAULT 0 CHECK (session_epoch >= 0),
    status                  TEXT        NOT NULL DEFAULT 'waiting_human'
        CHECK (status IN ('waiting_human', 'resumed', 'cancelled', 'expired')),
    continuation_state_enc  TEXT        NOT NULL DEFAULT '',
    expires_at              TIMESTAMPTZ NOT NULL,
    resumed_at              TIMESTAMPTZ NULL,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Strictly IMMUTABLE partial index predicates (never now())
CREATE INDEX IF NOT EXISTS idx_browser_handoffs_bot_waiting
    ON browser_handoffs (user_id, bot_id, created_at DESC)
    WHERE status = 'waiting_human';

CREATE INDEX IF NOT EXISTS idx_browser_handoffs_message
    ON browser_handoffs (user_id, message_id, created_at ASC);

CREATE INDEX IF NOT EXISTS idx_browser_handoffs_pending_expire
    ON browser_handoffs (expires_at ASC)
    WHERE status = 'waiting_human';

-- 2. Extend messages_status_check (preserving all 7 existing statuses + 'awaiting_browser_human')
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        WHERE c.conname = 'messages_status_check'
          AND t.relname = 'messages'
          AND c.connamespace = current_schema()::regnamespace
    ) THEN
        ALTER TABLE messages DROP CONSTRAINT messages_status_check;
    END IF;

    ALTER TABLE messages
        ADD CONSTRAINT messages_status_check
        CHECK (status IN (
            'streaming', 'awaiting_approval', 'awaiting_question',
            'awaiting_browser_human', 'completed', 'stopped', 'failed', 'superseded'
        ));
END $$;

-- 3. Extend sync_events_entity_type_check (preserving all 12 existing types + 'browser_handoff')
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
            'schedule', 'scheduled_send', 'email_automation', 'browser_handoff'
        ));
END $$;
