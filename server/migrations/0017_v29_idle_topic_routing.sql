-- =============================================================================
-- Fairy V2.9: Idle Topic Routing & Lightweight Carryover Summary
-- Strictly zero new PostgreSQL extensions; 100% idempotent and transaction-safe with zero table-rewrite locks.
-- =============================================================================

-- -----------------------------------------------------------------------------
-- Part 1: Extend topic_segments (closure timestamp, authoritative user clock,
--         background preheated summary, frozen carryover summary & routing meta)
-- -----------------------------------------------------------------------------
ALTER TABLE topic_segments
    ADD COLUMN IF NOT EXISTS ended_at                 TIMESTAMPTZ NULL,
    ADD COLUMN IF NOT EXISTS last_user_interaction_at TIMESTAMPTZ NULL,
    ADD COLUMN IF NOT EXISTS preheated_summary        TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS preheated_through_seq    BIGINT      NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS preheated_at             TIMESTAMPTZ NULL,
    ADD COLUMN IF NOT EXISTS carryover_summary        TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS routing_meta             JSONB       NOT NULL DEFAULT '{}'::jsonb;

-- Idempotent backfill for already-closed historical segments
UPDATE topic_segments
SET ended_at = updated_at
WHERE status = 'closed'
  AND ended_at IS NULL;

-- Check constraints strictly scoped to current_schema()
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_namespace n ON n.oid = c.connamespace
        WHERE n.nspname = current_schema()
          AND c.conname = 'chk_topic_segments_preheated_seq_nonneg'
    ) THEN
        ALTER TABLE topic_segments
            ADD CONSTRAINT chk_topic_segments_preheated_seq_nonneg
            CHECK (preheated_through_seq >= 0);
    END IF;
END $$;

-- -----------------------------------------------------------------------------
-- Part 2: Extend usage_ledger / bg_jobs enum constraints
-- -----------------------------------------------------------------------------
ALTER TABLE usage_ledger DROP CONSTRAINT IF EXISTS usage_ledger_call_type_check;
ALTER TABLE usage_ledger
    ADD CONSTRAINT usage_ledger_call_type_check
    CHECK (call_type IN (
        'chat_main', 'memory_extract', 'context_compact', 'memory_embedding',
        'scheduled_run', 'tool_search', 'memory_sleep', 'memory_rewrite',
        'topic_routing'
    ));

ALTER TABLE bg_jobs DROP CONSTRAINT IF EXISTS bg_jobs_kind_check;
ALTER TABLE bg_jobs
    ADD CONSTRAINT bg_jobs_kind_check
    CHECK (kind IN (
        'memory_extract', 'topic_compact', 'memory_embed', 'ttl_sweep',
        'attachment_gc', 'approval_expire', 'overflow_gc',
        'memory_sleep_sweep', 'memory_sleep_user', 'search_tokens_backfill',
        'topic_preheat'
    ));

-- -----------------------------------------------------------------------------
-- Part 3: Seed default V2.9 idle_topic_routing_policy in system_settings
-- -----------------------------------------------------------------------------
INSERT INTO system_settings (key, value_json)
VALUES (
    'idle_topic_routing_policy',
    '{
      "enabled": true,
      "idle_minutes": 30,
      "long_idle_hours": 24,
      "min_turns": 4,
      "min_tokens": 2000,
      "timeout_ms": 1000,
      "circuit_failures": 3,
      "circuit_cooldown_minutes": 30,
      "preheat_idle_minutes": 10,
      "carryover_max_tokens": 300
    }'::jsonb
)
ON CONFLICT (key) DO NOTHING;
