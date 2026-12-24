-- PRD v1.6 / V4.5: Add cloud-synced bot_sections table, bot ordering/section assignment columns,
-- and extend sync_events entity_type constraint for bot_section incremental sync.
-- Hard invariant: deleting a section NEVER deletes bots (ON DELETE SET NULL moves bots to ungrouped).

CREATE TABLE IF NOT EXISTS bot_sections (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    sort_order INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_bot_sections_user_sort
    ON bot_sections (user_id, sort_order ASC, created_at ASC);

ALTER TABLE bots
    ADD COLUMN IF NOT EXISTS section_id UUID NULL REFERENCES bot_sections(id) ON DELETE SET NULL;

ALTER TABLE bots
    ADD COLUMN IF NOT EXISTS sort_order INT NOT NULL DEFAULT 0;

ALTER TABLE bots
    ADD COLUMN IF NOT EXISTS pinned_order INT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_bots_user_section_sort
    ON bots (user_id, section_id, sort_order ASC, created_at ASC)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_bots_user_pinned_sort
    ON bots (user_id, pinned_order ASC, created_at ASC)
    WHERE deleted_at IS NULL AND is_pinned = true;

ALTER TABLE sync_events
    DROP CONSTRAINT IF EXISTS sync_events_entity_type_check;

ALTER TABLE sync_events
    ADD CONSTRAINT sync_events_entity_type_check
    CHECK (entity_type IN ('bot', 'bot_section', 'message', 'memory', 'blocklist', 'user_state'));
