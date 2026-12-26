-- Fairy Default Protected 'Fairy' Bot Rule Completion
-- Strictly incremental, idempotent, zero new PostgreSQL extensions.
-- Guarantees:
--   1. bots.is_default BOOLEAN NOT NULL DEFAULT FALSE exists on all deployments.
--   2. Partial unique index ensures at most one active default Bot per user.
--   3. Existing users who already have a non-deleted 'Fairy' Bot without is_default=TRUE
--      have their earliest active 'Fairy' Bot promoted in place (preserving customizations
--      and preventing duplicate 'Fairy' bots).
--   4. All remaining users (including active and pending accounts) without an active
--      is_default=TRUE Bot receive the protected default 'Fairy' Bot (spark / emerald).

-- 1. Ensure protected marker column exists.
ALTER TABLE bots
    ADD COLUMN IF NOT EXISTS is_default BOOLEAN NOT NULL DEFAULT FALSE;

-- 2. Partial unique index guaranteeing at most one active default Bot per user.
CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_user_default
    ON bots (user_id)
    WHERE is_default = TRUE AND deleted_at IS NULL;

-- 3. Promote the earliest active 'Fairy' Bot in place for users lacking an active default Bot.
UPDATE bots
SET is_default = TRUE,
    updated_at = now()
WHERE id IN (
    SELECT DISTINCT ON (b.user_id) b.id
    FROM bots b
    WHERE b.deleted_at IS NULL
      AND LOWER(BTRIM(b.name)) = 'fairy'
      AND NOT EXISTS (
          SELECT 1
          FROM bots d
          WHERE d.user_id = b.user_id
            AND d.is_default = TRUE
            AND d.deleted_at IS NULL
      )
    ORDER BY b.user_id, b.created_at ASC, b.id ASC
);

-- 4. Backfill the protected default 'Fairy' Bot for every remaining user without an active default Bot.
INSERT INTO bots (
    user_id, name, avatar, avatar_color, bio, system_prompt, model_id,
    auto_memory_enabled, allow_client_tools, section_id, sort_order, pinned_order, is_pinned, is_default
)
SELECT
    u.id, 'Fairy', 'spark', 'emerald', '', '', NULL,
    true, true, NULL, 0, 0, true, true
FROM users u
WHERE NOT EXISTS (
    SELECT 1
    FROM bots b
    WHERE b.user_id = u.id
      AND b.is_default = TRUE
      AND b.deleted_at IS NULL
)
ON CONFLICT DO NOTHING;
