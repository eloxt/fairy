-- =============================================================================
-- Fairy V2.14: Single-Active-Timeline Context Polishing
--   1. topic_segments: independent pending_compaction_* columns (70% async pre-compaction -> 80% 0ms promotion)
--   2. bg_jobs: extend bg_jobs_kind_check with 'context_precompact' (preserving all 11 existing kinds)
--   3. system_settings['memory_v3_policy']: idempotently backfill recall_light_gate_enabled = true
-- Strictly zero new PostgreSQL extensions; 100% idempotent and transaction-safe with zero table-rewrite locks.
-- =============================================================================

-- -----------------------------------------------------------------------------
-- Part 1: Extend topic_segments with independent pending compaction snapshot columns
-- -----------------------------------------------------------------------------
ALTER TABLE topic_segments
    ADD COLUMN IF NOT EXISTS pending_compaction_summary    TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS pending_compacted_through_seq BIGINT      NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS pending_compaction_created_at TIMESTAMPTZ NULL;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        WHERE c.conname = 'chk_topic_segments_pending_compacted_seq_nonneg'
          AND t.relname = 'topic_segments'
          AND c.connamespace = current_schema()::regnamespace
    ) THEN
        ALTER TABLE topic_segments
            ADD CONSTRAINT chk_topic_segments_pending_compacted_seq_nonneg
            CHECK (pending_compacted_through_seq >= 0);
    END IF;
END $$;

-- -----------------------------------------------------------------------------
-- Part 2: Extend bg_jobs.kind CHECK constraint to allow 'context_precompact'
--         (preserving all 11 existing kinds from 0017_v29_idle_topic_routing.sql)
-- -----------------------------------------------------------------------------
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        WHERE c.conname = 'bg_jobs_kind_check'
          AND t.relname = 'bg_jobs'
          AND c.connamespace = current_schema()::regnamespace
    ) THEN
        ALTER TABLE bg_jobs DROP CONSTRAINT bg_jobs_kind_check;
    END IF;

    ALTER TABLE bg_jobs
        ADD CONSTRAINT bg_jobs_kind_check
        CHECK (kind IN (
            'memory_extract',
            'topic_compact',
            'memory_embed',
            'ttl_sweep',
            'attachment_gc',
            'approval_expire',
            'overflow_gc',
            'memory_sleep_sweep',
            'memory_sleep_user',
            'search_tokens_backfill',
            'topic_preheat',
            'context_precompact'
        ));
END $$;

-- -----------------------------------------------------------------------------
-- Part 3: Idempotently backfill recall_light_gate_enabled = true into
--         system_settings['memory_v3_policy'] without overriding explicit false
-- -----------------------------------------------------------------------------
UPDATE system_settings
SET value_json = value_json || '{"recall_light_gate_enabled": true}'::jsonb,
    updated_at = now()
WHERE key = 'memory_v3_policy'
  AND jsonb_typeof(value_json) = 'object'
  AND NOT (value_json ? 'recall_light_gate_enabled');
