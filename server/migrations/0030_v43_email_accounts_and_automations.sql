-- 0030_v43_email_accounts_and_automations.sql
-- Fairy V4.3: Hosted Email (IMAP/SMTP) accounts, folder polling cursors,
-- four-stage funnel email automations, run deduplication/audit, and send idempotency.
-- Strictly incremental, transaction-safe, current_schema()-safe,
-- and without non-IMMUTABLE index predicates.

-- 1. Hosted user email accounts (IMAP + SMTP credentials encrypted with SecretBox enc:v1: AES-256-GCM)
CREATE TABLE IF NOT EXISTS user_email_accounts (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider_preset       TEXT        NOT NULL DEFAULT 'custom'
        CHECK (provider_preset IN (
            'gmail', 'icloud', 'outlook', 'qq', 'qq_exmail',
            'netease_163', 'netease_126', 'netease_yeah', 'netease_qiye',
            'aliyun', 'feishu', 'sina', 'fastmail', 'custom'
        )),
    display_name          TEXT        NOT NULL DEFAULT '',
    email_address         CITEXT      NOT NULL,
    username              TEXT        NOT NULL,
    password_enc          TEXT        NOT NULL,
    imap_host             TEXT        NOT NULL,
    imap_port             INT         NOT NULL CHECK (imap_port BETWEEN 1 AND 65535 AND imap_port <> 25),
    imap_tls_mode         TEXT        NOT NULL DEFAULT 'tls' CHECK (imap_tls_mode IN ('tls', 'starttls')),
    send_enabled          BOOLEAN     NOT NULL DEFAULT TRUE,
    smtp_host             TEXT        NOT NULL DEFAULT '',
    smtp_port             INT         NOT NULL DEFAULT 465 CHECK ((smtp_port = 0 AND send_enabled = FALSE) OR (smtp_port BETWEEN 1 AND 65535 AND smtp_port <> 25)),
    smtp_tls_mode         TEXT        NOT NULL DEFAULT 'tls' CHECK (smtp_tls_mode IN ('tls', 'starttls')),
    smtp_username         TEXT        NOT NULL DEFAULT '',
    smtp_password_enc     TEXT        NOT NULL DEFAULT '',
    allow_private_ip      BOOLEAN     NOT NULL DEFAULT FALSE,
    is_default            BOOLEAN     NOT NULL DEFAULT FALSE,
    status                TEXT        NOT NULL DEFAULT 'connected'
        CHECK (status IN ('connected', 'needs_reauth', 'error', 'disabled')),
    last_error            TEXT        NOT NULL DEFAULT '',
    consecutive_failures  INT         NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    last_tested_at        TIMESTAMPTZ NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_user_email_accounts_user_addr UNIQUE (user_id, email_address)
);

CREATE INDEX IF NOT EXISTS idx_user_email_accounts_user
    ON user_email_accounts (user_id, created_at ASC);

CREATE UNIQUE INDEX IF NOT EXISTS idx_user_email_accounts_single_default
    ON user_email_accounts (user_id)
    WHERE is_default = TRUE;

-- 2. Per-(account, folder) IMAP polling cursors & adaptive backoff scheduler state (Phase 2 ready)
CREATE TABLE IF NOT EXISTS email_folder_cursors (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id            UUID        NOT NULL REFERENCES user_email_accounts(id) ON DELETE CASCADE,
    folder                TEXT        NOT NULL DEFAULT 'INBOX',
    uid_validity          BIGINT      NOT NULL DEFAULT 0 CHECK (uid_validity >= 0),
    last_seen_uid         BIGINT      NOT NULL DEFAULT 0 CHECK (last_seen_uid >= 0),
    initialized           BOOLEAN     NOT NULL DEFAULT FALSE,
    poll_interval_seconds INT         NOT NULL DEFAULT 60 CHECK (poll_interval_seconds BETWEEN 15 AND 900),
    next_poll_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    locked_until          TIMESTAMPTZ NULL,
    locked_by             TEXT        NOT NULL DEFAULT '',
    consecutive_errors    INT         NOT NULL DEFAULT 0 CHECK (consecutive_errors >= 0),
    last_error            TEXT        NOT NULL DEFAULT '',
    last_polled_at        TIMESTAMPTZ NULL,
    last_new_mail_at      TIMESTAMPTZ NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_email_folder_cursors_acct_folder UNIQUE (account_id, folder)
);

CREATE INDEX IF NOT EXISTS idx_email_folder_cursors_due
    ON email_folder_cursors (next_poll_at ASC, locked_until);

-- 3. Email-arrival automation rules (scoped to user + bot + email account; Phase 2 ready)
CREATE TABLE IF NOT EXISTS email_automations (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id                UUID        NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    account_id            UUID        NOT NULL REFERENCES user_email_accounts(id) ON DELETE CASCADE,
    title                 TEXT        NOT NULL,
    folder                TEXT        NOT NULL DEFAULT 'INBOX',
    from_filters          JSONB       NOT NULL DEFAULT '[]'::jsonb,
    subject_contains      JSONB       NOT NULL DEFAULT '[]'::jsonb,
    condition_prompt      TEXT        NOT NULL DEFAULT '',
    instruction           TEXT        NOT NULL,
    silent_if_no_change   BOOLEAN     NOT NULL DEFAULT FALSE,
    status                TEXT        NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'paused')),
    pause_reason          TEXT        NOT NULL DEFAULT ''
        CHECK (pause_reason IN ('', 'user_paused', 'unread_spend_guard', 'consecutive_failures', 'account_error')),
    unread_streak         INT         NOT NULL DEFAULT 0 CHECK (unread_streak >= 0),
    consecutive_failures  INT         NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    last_check_status     TEXT        NOT NULL DEFAULT ''
        CHECK (last_check_status IN ('', 'triggered', 'silent_no_output', 'filtered', 'failed')),
    last_triggered_at     TIMESTAMPTZ NULL,
    last_checked_at       TIMESTAMPTZ NULL,
    created_by            TEXT        NOT NULL DEFAULT 'chat' CHECK (created_by IN ('chat', 'ui')),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_email_automations_user_bot
    ON email_automations (user_id, bot_id, status, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_email_automations_account_folder_active
    ON email_automations (account_id, folder)
    WHERE status = 'active';

-- 4. Per-(automation, uid_validity, email_uid) deduplication & four-stage funnel audit trail
CREATE TABLE IF NOT EXISTS email_automation_runs (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    automation_id         UUID        NOT NULL REFERENCES email_automations(id) ON DELETE CASCADE,
    user_id               UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id                UUID        NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    account_id            UUID        NOT NULL REFERENCES user_email_accounts(id) ON DELETE CASCADE,
    uid_validity          BIGINT      NOT NULL CHECK (uid_validity >= 0),
    email_uid             BIGINT      NOT NULL CHECK (email_uid > 0),
    message_id_header     TEXT        NOT NULL DEFAULT '',
    sender_address        TEXT        NOT NULL DEFAULT '',
    subject_preview       TEXT        NOT NULL DEFAULT '',
    stage_reached         TEXT        NOT NULL DEFAULT 'claimed'
        CHECK (stage_reached IN ('claimed', 'hard_filtered', 'gate_rejected', 'agent_running', 'triggered', 'silent_no_output', 'failed')),
    decision_confidence   DOUBLE PRECISION NULL,
    assistant_message_id  UUID        NULL REFERENCES messages(id) ON DELETE SET NULL,
    error_message         TEXT        NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at           TIMESTAMPTZ NULL,
    CONSTRAINT uq_email_automation_runs_dedupe UNIQUE (automation_id, uid_validity, email_uid)
);

CREATE INDEX IF NOT EXISTS idx_email_automation_runs_automation_recent
    ON email_automation_runs (automation_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_email_automation_runs_created_at
    ON email_automation_runs (created_at ASC);

-- 5. Idempotency ledger for approved email_send operations (prevents double-send on crash/retry)
CREATE TABLE IF NOT EXISTS email_send_receipts (
    operation_id          UUID        PRIMARY KEY,
    user_id               UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id            UUID        NULL REFERENCES user_email_accounts(id) ON DELETE SET NULL,
    smtp_message_id       TEXT        NOT NULL,
    recipient_summary     TEXT        NOT NULL DEFAULT '',
    subject_preview       TEXT        NOT NULL DEFAULT '',
    status                TEXT        NOT NULL CHECK (status IN ('sending', 'sent', 'failed', 'unknown')),
    error_message         TEXT        NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_email_send_receipts_user_created
    ON email_send_receipts (user_id, created_at DESC);

-- 6. Extend sync_events_entity_type_check (preserving all 11 existing types + 'email_automation')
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
            'schedule', 'scheduled_send', 'email_automation'
        ));
END $$;

-- 7. Extend usage_ledger_call_type_check (preserving all 9 existing types + 'email_gate', 'email_trigger')
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        WHERE c.conname = 'usage_ledger_call_type_check'
          AND t.relname = 'usage_ledger'
          AND c.connamespace = current_schema()::regnamespace
    ) THEN
        ALTER TABLE usage_ledger DROP CONSTRAINT usage_ledger_call_type_check;
    END IF;

    ALTER TABLE usage_ledger
        ADD CONSTRAINT usage_ledger_call_type_check
        CHECK (call_type IN (
            'chat_main', 'memory_extract', 'context_compact', 'memory_embedding',
            'scheduled_run', 'tool_search', 'memory_sleep', 'memory_rewrite',
            'topic_routing', 'email_gate', 'email_trigger'
        ));
END $$;

-- 8. Seed default email_policy in system_settings (idempotent)
INSERT INTO system_settings (key, value_json)
VALUES (
    'email_policy',
    '{
        "max_accounts_per_user": 10,
        "max_active_automations_per_user": 20,
        "spend_guard_unread_limit": 3,
        "max_consecutive_failures": 5,
        "poll_active_seconds": 15,
        "poll_normal_seconds": 60,
        "poll_idle_seconds": 300,
        "poll_max_backoff_seconds": 900,
        "gate_confidence_threshold": 0.65,
        "run_retention_days": 30
    }'::jsonb
)
ON CONFLICT (key) DO NOTHING;
