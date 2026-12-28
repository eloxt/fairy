-- =============================================================================
-- Fairy V2.7: Context Management & KV Cache Optimization (Alma Personal Agent parity)
-- 严格零新增 PostgreSQL 扩展，100% 幂等可重入
-- =============================================================================

-- -----------------------------------------------------------------------------
-- Part 1: 不可变每轮用户上下文快照表 message_turn_contexts
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS message_turn_contexts (
    message_id       UUID        PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    user_id          UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id           UUID        NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    segment_id       UUID        NULL REFERENCES topic_segments(id) ON DELETE SET NULL,
    memory_block     TEXT        NOT NULL DEFAULT '',
    dynamic_block    TEXT        NOT NULL DEFAULT '',
    attachment_block TEXT        NOT NULL DEFAULT '',
    once_tags        JSONB       NOT NULL DEFAULT '[]'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_message_turn_contexts_user_bot
    ON message_turn_contexts (user_id, bot_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_message_turn_contexts_segment
    ON message_turn_contexts (segment_id)
    WHERE segment_id IS NOT NULL;

-- -----------------------------------------------------------------------------
-- Part 2: 扩展 topic_segments（Checkpoint Compaction + 真实 API 水位 + 多标记清理水线）
-- -----------------------------------------------------------------------------
ALTER TABLE topic_segments
    ADD COLUMN IF NOT EXISTS compacted_through_seq     BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS compaction_summary        TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS compaction_state          TEXT    NOT NULL DEFAULT 'normal',
    ADD COLUMN IF NOT EXISTS compaction_count          INT     NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_prompt_input_tokens  BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_prompt_est_tokens    BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_prompt_was_compacted BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS tool_clear_marks          JSONB   NOT NULL DEFAULT '[]'::jsonb;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_namespace n ON n.oid = c.connamespace
        WHERE n.nspname = current_schema()
          AND c.conname = 'chk_topic_segments_compaction_state'
    ) THEN
        ALTER TABLE topic_segments
            ADD CONSTRAINT chk_topic_segments_compaction_state
            CHECK (compaction_state IN ('normal', 'verify', 'suspended'));
    END IF;
END $$;

-- -----------------------------------------------------------------------------
-- Part 3: 跨轮紧凑工具调用轨迹表 message_tool_steps
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS message_tool_steps (
    id                   UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id               UUID        NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    assistant_message_id UUID        NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    step_index           INT         NOT NULL,
    assistant_text       TEXT        NOT NULL DEFAULT '',
    tool_calls           JSONB       NOT NULL DEFAULT '[]'::jsonb,
    tool_results         JSONB       NOT NULL DEFAULT '[]'::jsonb,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_message_tool_steps_msg_step UNIQUE (assistant_message_id, step_index)
);

CREATE INDEX IF NOT EXISTS idx_message_tool_steps_lookup
    ON message_tool_steps (user_id, bot_id, assistant_message_id, step_index ASC);

CREATE INDEX IF NOT EXISTS idx_message_tool_steps_created_at
    ON message_tool_steps (created_at ASC);

-- -----------------------------------------------------------------------------
-- Part 4: 扩展 models 表 api_format（OpenAI Chat / Responses API 路由）
-- -----------------------------------------------------------------------------
ALTER TABLE models
    ADD COLUMN IF NOT EXISTS api_format TEXT NOT NULL DEFAULT 'auto';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_namespace n ON n.oid = c.connamespace
        WHERE n.nspname = current_schema()
          AND c.conname = 'chk_models_api_format'
    ) THEN
        ALTER TABLE models
            ADD CONSTRAINT chk_models_api_format
            CHECK (api_format IN ('auto', 'openai_chat', 'openai_responses'));
    END IF;
END $$;

-- -----------------------------------------------------------------------------
-- Part 5: 一次性幂等回填存量已知支持 Prompt Caching 的模型族 supports_caching = true
-- 兼容 anthropic/、openai/、google/、deepseek/ 等中转前缀
-- -----------------------------------------------------------------------------
UPDATE models
SET supports_caching = true,
    updated_at = now()
WHERE supports_caching = false
  AND provider IN ('anthropic', 'openai_compat', 'gemini')
  AND regexp_replace(lower(btrim(provider_model_id)), '^.*/', '') ~ '^(claude-(3[-.]5|3[-.]7|4|sonnet-4|opus-4|haiku-4)|gemini-(2\.0|2\.5|3)|gpt-(4o|4\.1|5)|o3($|[-.])|o4($|[-.])|deepseek-)';
