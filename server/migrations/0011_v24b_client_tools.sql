-- Fairy V2.4-B (Phase 2) Schema Migration
-- Strictly incremental, idempotent, zero new PostgreSQL extensions.
-- Adds:
--   1. messages.ui_blocks / messages.todo_items JSONB columns
--   2. bots.allow_client_tools per-bot client tool isolation toggle (default true)
--   3. tool_approvals client target / UI preview columns + 'stopped' status
--   4. tool_questions table for structured clarification questionnaires (ask_user_question)
--   5. messages.status += 'awaiting_question', sync_events.entity_type += 'question'

-- 1. messages: structured native UI blocks & todo progress strip
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS ui_blocks JSONB NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS todo_items JSONB NOT NULL DEFAULT '[]'::jsonb;

-- 2. bots: per-bot client tool isolation toggle (default enabled)
ALTER TABLE bots
    ADD COLUMN IF NOT EXISTS allow_client_tools BOOLEAN NOT NULL DEFAULT true;

-- 3. tool_approvals: client target / preview metadata + 'stopped' terminal status
ALTER TABLE tool_approvals
    ADD COLUMN IF NOT EXISTS execution_target TEXT NOT NULL DEFAULT 'server'
        CHECK (execution_target IN ('server', 'client'));

ALTER TABLE tool_approvals
    ADD COLUMN IF NOT EXISTS client_instance_id TEXT NOT NULL DEFAULT '';

ALTER TABLE tool_approvals
    ADD COLUMN IF NOT EXISTS diff_preview TEXT NOT NULL DEFAULT '';

ALTER TABLE tool_approvals
    ADD COLUMN IF NOT EXISTS reveal_path TEXT NOT NULL DEFAULT '';

ALTER TABLE tool_approvals
    ADD COLUMN IF NOT EXISTS ui_meta JSONB NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE tool_approvals DROP CONSTRAINT IF EXISTS tool_approvals_status_check;
ALTER TABLE tool_approvals
    ADD CONSTRAINT tool_approvals_status_check
    CHECK (status IN ('pending', 'executing', 'succeeded', 'failed', 'canceled', 'expired', 'stopped'));

ALTER TABLE tool_approvals DROP CONSTRAINT IF EXISTS tool_approvals_cancel_reason_check;
ALTER TABLE tool_approvals
    ADD CONSTRAINT tool_approvals_cancel_reason_check
    CHECK (cancel_reason IN ('', 'user_canceled', 'superseded_by_verbal_edit', 'expired', 'user_stopped'));

-- 4. tool_questions: structured user clarification questionnaire state machine
CREATE TABLE IF NOT EXISTS tool_questions (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id                 UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id                  UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    message_id              UUID NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    run_id                  UUID NULL,
    tool_call_id            TEXT NOT NULL,
    questions_json          JSONB NOT NULL,
    answers_json            JSONB NULL,
    continuation_state_enc  TEXT NOT NULL,
    status                  TEXT NOT NULL DEFAULT 'pending'
                            CHECK (status IN ('pending', 'answered', 'answered_by_message', 'canceled', 'expired')),
    answered_by_message_id  UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    answered_at             TIMESTAMPTZ NULL,
    expires_at              TIMESTAMPTZ NOT NULL,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_tool_questions_user_bot_pending
    ON tool_questions (user_id, bot_id, created_at DESC)
    WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_tool_questions_message
    ON tool_questions (user_id, message_id, created_at ASC);

-- 5. messages.status: add 'awaiting_question'
ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_status_check;
ALTER TABLE messages
    ADD CONSTRAINT messages_status_check
    CHECK (status IN ('streaming', 'awaiting_approval', 'awaiting_question', 'completed', 'stopped', 'failed', 'superseded'));

-- 6. sync_events.entity_type: add 'question'
ALTER TABLE sync_events DROP CONSTRAINT IF EXISTS sync_events_entity_type_check;
ALTER TABLE sync_events
    ADD CONSTRAINT sync_events_entity_type_check
    CHECK (entity_type IN ('bot', 'bot_section', 'message', 'memory', 'blocklist', 'user_state', 'connection', 'approval', 'question', 'schedule'));
