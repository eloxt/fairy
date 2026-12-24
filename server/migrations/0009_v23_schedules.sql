-- Fairy V2.3: Proactive scheduled tasks & reminders, idempotent run windows,
-- and 'scheduled_run' usage billing dimension.

-- 1. Schedules definition table (zero-Cron human-friendly recurrence model).
CREATE TABLE IF NOT EXISTS schedules (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    instruction TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('once', 'daily', 'weekdays', 'weekly', 'monthly')),
    run_at TIMESTAMPTZ NULL,
    time_of_day TEXT NOT NULL DEFAULT '',
    weekdays SMALLINT[] NOT NULL DEFAULT '{}',
    day_of_month SMALLINT NULL CHECK (day_of_month IS NULL OR (day_of_month BETWEEN 1 AND 31)),
    last_day_of_month BOOLEAN NOT NULL DEFAULT false,
    timezone TEXT NOT NULL DEFAULT 'UTC',
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused', 'completed', 'deleted')),
    pause_reason TEXT NOT NULL DEFAULT '',
    next_run_at TIMESTAMPTZ NULL,
    last_run_at TIMESTAMPTZ NULL,
    consecutive_failures INT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT 'chat' CHECK (created_by IN ('chat', 'ui')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_schedules_due
    ON schedules (status, next_run_at ASC)
    WHERE status = 'active' AND next_run_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_schedules_user_bot_status
    ON schedules (user_id, bot_id, status, next_run_at ASC NULLS LAST);

-- 2. Idempotent execution history per (schedule_id, window_key).
CREATE TABLE IF NOT EXISTS schedule_runs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    schedule_id UUID NOT NULL REFERENCES schedules(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    window_key TEXT NOT NULL,
    scheduled_for TIMESTAMPTZ NOT NULL,
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('pending', 'queued', 'running', 'succeeded', 'awaiting_approval', 'failed', 'skipped', 'skipped_missed', 'late_noticed')),
    retry_after TIMESTAMPTZ NULL,
    backoff_attempts INT NOT NULL DEFAULT 0,
    assistant_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    approval_id UUID NULL REFERENCES tool_approvals(id) ON DELETE SET NULL,
    error_message TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ NULL,
    finished_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_schedule_runs_window UNIQUE (schedule_id, window_key)
);

CREATE INDEX IF NOT EXISTS idx_schedule_runs_queued
    ON schedule_runs (status, retry_after ASC NULLS FIRST)
    WHERE status = 'queued';

CREATE INDEX IF NOT EXISTS idx_schedule_runs_schedule_time
    ON schedule_runs (schedule_id, created_at DESC);

-- 3. Default schedule policy in system_settings.
INSERT INTO system_settings (key, value_json)
VALUES ('schedule_policy', '{"max_active_per_user":20,"catchup_window_minutes":15,"once_late_notice_max_hours":24,"max_consecutive_failures":3}'::jsonb)
ON CONFLICT (key) DO NOTHING;

-- 4. Extend usage_ledger call_type constraint for 'scheduled_run' billing dimension.
ALTER TABLE usage_ledger
    DROP CONSTRAINT IF EXISTS usage_ledger_call_type_check;

ALTER TABLE usage_ledger
    ADD CONSTRAINT usage_ledger_call_type_check
    CHECK (call_type IN ('chat_main', 'memory_extract', 'context_compact', 'memory_embedding', 'scheduled_run'));

-- 5. Extend sync_events entity_type constraint for 'schedule'.
ALTER TABLE sync_events
    DROP CONSTRAINT IF EXISTS sync_events_entity_type_check;

ALTER TABLE sync_events
    ADD CONSTRAINT sync_events_entity_type_check
    CHECK (entity_type IN ('bot', 'bot_section', 'message', 'memory', 'blocklist', 'user_state', 'connection', 'approval', 'schedule'));
