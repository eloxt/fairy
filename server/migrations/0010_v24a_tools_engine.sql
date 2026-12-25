-- server/migrations/0010_v24a_tools_engine.sql
-- Fairy V2.4-A: Tool Engine v2 monotonic loaded_tools, output watermark,
-- content-addressed overflow store, message tool traces, and web_search config.
-- Zero new PostgreSQL extensions; fully idempotent.

-- 1. Monotonic loaded_tools & batch tool-output clearing watermark on topic_segments.
ALTER TABLE topic_segments
    ADD COLUMN IF NOT EXISTS loaded_tools JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS tool_outputs_cleared_through BIGINT NOT NULL DEFAULT 0;

-- 2. Persisted user-facing tool traces (read-only merged capsules & L2/L3 receipts)
--    and web_search source citations for reply-bottom citation bar.
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS tool_traces JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS citations JSONB NOT NULL DEFAULT '[]'::jsonb;

-- 3. Content-addressed tool overflow store (read_only container & multi-replica safe).
CREATE TABLE IF NOT EXISTS tool_overflow_blobs (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    ref_id TEXT NOT NULL,            -- e.g. 'ovf_' + hex(sha256)[:16]
    content TEXT NOT NULL,           -- PG TOAST auto-compressed, hard cap 2 MiB
    char_count INT NOT NULL,
    byte_size INT NOT NULL,
    tool_name TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_accessed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL, -- default +24h
    PRIMARY KEY (user_id, ref_id)
);

CREATE INDEX IF NOT EXISTS idx_tool_overflow_user_lru
    ON tool_overflow_blobs (user_id, last_accessed_at ASC);

CREATE INDEX IF NOT EXISTS idx_tool_overflow_expires
    ON tool_overflow_blobs (expires_at ASC);

-- 4. Verbal approval & cancellation reason audit metadata on tool_approvals.
ALTER TABLE tool_approvals
    ADD COLUMN IF NOT EXISTS decided_via TEXT NOT NULL DEFAULT ''
        CHECK (decided_via IN ('', 'button', 'verbal', 'timeout', 'system')),
    ADD COLUMN IF NOT EXISTS decided_by_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS cancel_reason TEXT NOT NULL DEFAULT ''
        CHECK (cancel_reason IN ('', 'user_canceled', 'superseded_by_verbal_edit', 'expired'));

-- 5. Default web_search_config in system_settings (disabled until admin configures).
INSERT INTO system_settings (key, value_json)
VALUES ('web_search_config', '{"enabled":false,"provider":"tavily","base_url":"","api_key_enc":"","timeout_seconds":12}'::jsonb)
ON CONFLICT (key) DO NOTHING;

-- 6. Extend usage_ledger call_type constraint for 'tool_search'.
ALTER TABLE usage_ledger
    DROP CONSTRAINT IF EXISTS usage_ledger_call_type_check;

ALTER TABLE usage_ledger
    ADD CONSTRAINT usage_ledger_call_type_check
    CHECK (call_type IN ('chat_main', 'memory_extract', 'context_compact', 'memory_embedding', 'scheduled_run', 'tool_search'));

-- 7. Extend bg_jobs kind constraint for 'overflow_gc'.
ALTER TABLE bg_jobs
    DROP CONSTRAINT IF EXISTS bg_jobs_kind_check;

ALTER TABLE bg_jobs
    ADD CONSTRAINT bg_jobs_kind_check
    CHECK (kind IN ('memory_extract', 'topic_compact', 'memory_embed', 'ttl_sweep', 'attachment_gc', 'approval_expire', 'overflow_gc'));
