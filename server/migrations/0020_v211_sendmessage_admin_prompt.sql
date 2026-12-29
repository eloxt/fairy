-- =============================================================================
-- Fairy V2.11: send_message Multi-Bubble Turns & Admin Editable System Prompt
-- Idempotent DDL: no extension creation, no concurrent index builds, all constraints scoped to current_schema().
-- =============================================================================

-- -----------------------------------------------------------------------------
-- Part 1: Extend messages for multi-bubble run attribution & lazy artifact carrier
-- -----------------------------------------------------------------------------
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS run_id       UUID    NULL,
    ADD COLUMN IF NOT EXISTS bubble_index INT     NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS is_carrier   BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS turn_outcome TEXT    NOT NULL DEFAULT '';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE n.nspname = current_schema()
          AND t.relname = 'messages'
          AND c.conname = 'chk_messages_bubble_index_nonneg'
    ) THEN
        ALTER TABLE messages
            ADD CONSTRAINT chk_messages_bubble_index_nonneg
            CHECK (bubble_index >= 0);
    END IF;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE n.nspname = current_schema()
          AND t.relname = 'messages'
          AND c.conname = 'chk_messages_turn_outcome'
    ) THEN
        ALTER TABLE messages
            ADD CONSTRAINT chk_messages_turn_outcome
            CHECK (turn_outcome IN ('', 'completed', 'stopped', 'failed'));
    END IF;
END $$;

-- Fast lookup for turn-group Retry supersede & QuickChat multi-bubble aggregation
CREATE INDEX IF NOT EXISTS idx_messages_bot_parent_user
    ON messages (user_id, bot_id, parent_user_message_id, seq ASC)
    WHERE parent_user_message_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_messages_bot_run
    ON messages (user_id, bot_id, run_id, seq ASC)
    WHERE run_id IS NOT NULL;

-- -----------------------------------------------------------------------------
-- Part 2: Extend topic_segments for Epoch-pinned Admin System Prompt snapshot
-- -----------------------------------------------------------------------------
ALTER TABLE topic_segments
    ADD COLUMN IF NOT EXISTS system_prompt_version  BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS system_prompt_snapshot TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS system_prompt_hash     TEXT   NOT NULL DEFAULT '';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE n.nspname = current_schema()
          AND t.relname = 'topic_segments'
          AND c.conname = 'chk_topic_segments_sysprompt_ver_nonneg'
    ) THEN
        ALTER TABLE topic_segments
            ADD CONSTRAINT chk_topic_segments_sysprompt_ver_nonneg
            CHECK (system_prompt_version >= 0);
    END IF;
END $$;
