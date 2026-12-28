-- =============================================================================
-- Fairy V2.8: Memory v3
--   1. Zero-extension Pure-Go Chinese Hybrid Tokenizer (native PG tsvector + GIN)
--   2. Multi-dimensional Cognitive Reranking (access_count / last_accessed_at)
--   3. Four-kind Internal Cognitive Stratification (profile/procedural/semantic/episodic)
--   4. Pure-PG Bi-temporal Fact Version Chain (valid_from/valid_until/superseded_by/fact_group_id)
--   5. Alma Stability Practices (L2 temporal guard, post-extract complete/cancel, extract health)
-- Strictly zero new PostgreSQL extensions; 100% idempotent and transaction-safe.
-- =============================================================================

-- -----------------------------------------------------------------------------
-- Part 1: Extend memories table (cognitive kinds, ACT-R access stats,
--         bi-temporal version chain, and native hybrid search_tsv)
-- -----------------------------------------------------------------------------
ALTER TABLE memories
    ADD COLUMN IF NOT EXISTS memory_kind      TEXT        NOT NULL DEFAULT 'semantic',
    ADD COLUMN IF NOT EXISTS access_count     INT         NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_accessed_at TIMESTAMPTZ NULL,
    ADD COLUMN IF NOT EXISTS valid_from       TIMESTAMPTZ NULL,
    ADD COLUMN IF NOT EXISTS valid_until      TIMESTAMPTZ NULL,
    ADD COLUMN IF NOT EXISTS superseded_by    UUID        NULL REFERENCES memories(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS fact_group_id    UUID        NULL,
    ADD COLUMN IF NOT EXISTS search_tsv       TSVECTOR    NULL;

-- Idempotent backfill for existing rows (re-runnable with zero side effects)
UPDATE memories
SET memory_kind = 'episodic'
WHERE memory_kind = 'semantic'
  AND expires_at IS NOT NULL;

UPDATE memories
SET valid_from = created_at
WHERE valid_from IS NULL;

UPDATE memories
SET valid_until = COALESCE(expires_at, updated_at)
WHERE valid_until IS NULL
  AND status IN ('expired', 'superseded', 'deleted');

UPDATE memories
SET fact_group_id = id
WHERE fact_group_id IS NULL;

ALTER TABLE memories
    ALTER COLUMN valid_from SET DEFAULT now(),
    ALTER COLUMN valid_from SET NOT NULL,
    ALTER COLUMN fact_group_id SET NOT NULL;

-- Check constraints strictly scoped to current_schema()
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_namespace n ON n.oid = c.connamespace
        WHERE n.nspname = current_schema()
          AND c.conname = 'chk_memories_memory_kind'
    ) THEN
        ALTER TABLE memories
            ADD CONSTRAINT chk_memories_memory_kind
            CHECK (memory_kind IN ('profile', 'procedural', 'semantic', 'episodic'));
    END IF;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_namespace n ON n.oid = c.connamespace
        WHERE n.nspname = current_schema()
          AND c.conname = 'chk_memories_access_count_nonneg'
    ) THEN
        ALTER TABLE memories
            ADD CONSTRAINT chk_memories_access_count_nonneg
            CHECK (access_count >= 0);
    END IF;
END $$;

ALTER TABLE memories DROP CONSTRAINT IF EXISTS memories_archived_reason_check;
ALTER TABLE memories
    ADD CONSTRAINT memories_archived_reason_check
    CHECK (archived_reason IN (
        '', 'exact_dup', 'expired', 'similarity_merge',
        'llm_synthesis', 'budget_evict', 'completed', 'canceled', 'superseded'
    ));

-- Indexes on memories: bi-temporal version chain, active valid kind slot,
-- partial GIN tsvector (near-zero migration lock), and tiny pending backfill index.
CREATE INDEX IF NOT EXISTS idx_memories_fact_group
    ON memories (user_id, fact_group_id, valid_from ASC, created_at ASC);

CREATE INDEX IF NOT EXISTS idx_memories_active_valid_kind
    ON memories (user_id, bot_id, tier, memory_kind, created_at ASC, id ASC)
    WHERE status = 'active' AND valid_until IS NULL;

CREATE INDEX IF NOT EXISTS idx_memories_search_tsv
    ON memories USING GIN (search_tsv)
    WHERE search_tsv IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_memories_backfill_null_tsv
    ON memories (created_at DESC, id)
    WHERE search_tsv IS NULL AND content <> '';

-- -----------------------------------------------------------------------------
-- Part 2: Extend topic_segments (hybrid search_tsv + Epoch-pinned procedural snapshot)
-- -----------------------------------------------------------------------------
ALTER TABLE topic_segments
    ADD COLUMN IF NOT EXISTS search_tsv          TSVECTOR NULL,
    ADD COLUMN IF NOT EXISTS procedural_snapshot TEXT     NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_topic_segments_search_tsv
    ON topic_segments USING GIN (search_tsv)
    WHERE search_tsv IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_topic_segments_backfill_null_tsv
    ON topic_segments (created_at DESC, id)
    WHERE search_tsv IS NULL AND (summary <> '' OR COALESCE(cardinality(key_entities), 0) > 0);

-- -----------------------------------------------------------------------------
-- Part 3: Extend messages (hybrid search_tsv + partial GIN index)
-- -----------------------------------------------------------------------------
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS search_tsv TSVECTOR NULL;

CREATE INDEX IF NOT EXISTS idx_messages_search_tsv
    ON messages USING GIN (search_tsv)
    WHERE search_tsv IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_messages_backfill_null_tsv
    ON messages (created_at DESC, id)
    WHERE search_tsv IS NULL AND content <> '' AND status NOT IN ('superseded', 'failed');

-- -----------------------------------------------------------------------------
-- Part 4: Extend memory_revisions / usage_ledger / bg_jobs enum constraints
-- -----------------------------------------------------------------------------
ALTER TABLE memory_revisions DROP CONSTRAINT IF EXISTS memory_revisions_action_check;
ALTER TABLE memory_revisions
    ADD CONSTRAINT memory_revisions_action_check
    CHECK (action IN (
        'create', 'update', 'delete', 'archive', 'restore', 'forget', 'revert',
        'sleep_archive', 'sleep_merge', 'supersede', 'complete', 'cancel'
    ));

ALTER TABLE usage_ledger DROP CONSTRAINT IF EXISTS usage_ledger_call_type_check;
ALTER TABLE usage_ledger
    ADD CONSTRAINT usage_ledger_call_type_check
    CHECK (call_type IN (
        'chat_main', 'memory_extract', 'context_compact', 'memory_embedding',
        'scheduled_run', 'tool_search', 'memory_sleep', 'memory_rewrite'
    ));

ALTER TABLE bg_jobs DROP CONSTRAINT IF EXISTS bg_jobs_kind_check;
ALTER TABLE bg_jobs
    ADD CONSTRAINT bg_jobs_kind_check
    CHECK (kind IN (
        'memory_extract', 'topic_compact', 'memory_embed', 'ttl_sweep',
        'attachment_gc', 'approval_expire', 'overflow_gc',
        'memory_sleep_sweep', 'memory_sleep_user', 'search_tokens_backfill'
    ));

-- -----------------------------------------------------------------------------
-- Part 5: Seed default V2.8 Memory v3 policy in system_settings (idempotent)
-- -----------------------------------------------------------------------------
INSERT INTO system_settings (key, value_json)
VALUES (
    'memory_v3_policy',
    '{
      "procedural_max_count": 15,
      "procedural_max_tokens": 600,
      "query_rewrite_enabled": true,
      "query_rewrite_timeout_ms": 1500,
      "query_rewrite_cb_threshold": 3,
      "query_rewrite_cb_cooldown_minutes": 30,
      "query_rewrite_fallback_to_main": false,
      "backfill_batch_size": 200
    }'::jsonb
)
ON CONFLICT (key) DO NOTHING;
