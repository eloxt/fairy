-- Fairy V1.8 (V4.7): User personal avatar storage (lightweight metadata on users + dedicated BYTEA table)
-- and database-level idempotent guarantee for each active user's default 'Fairy' assistant.

-- 1. Lightweight avatar timestamp on users so list/auth queries never load avatar BYTEA payloads.
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS avatar_updated_at TIMESTAMPTZ NULL;

-- 2. Dedicated user_avatars table (max 2 MiB; strict PNG/JPEG/WebP content types; CASCADE delete with user).
CREATE TABLE IF NOT EXISTS user_avatars (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    content_type TEXT NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg', 'image/webp')),
    data BYTEA NOT NULL CHECK (octet_length(data) > 0 AND octet_length(data) <= 2097152),
    etag TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 3. Database-level partial unique index guaranteeing at most one active default assistant per user.
CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_single_default_per_user
    ON bots (user_id)
    WHERE is_default = TRUE AND deleted_at IS NULL;

-- 4. Idempotently backfill the default protected 'Fairy' assistant for any existing active user missing one.
INSERT INTO bots (
    user_id, name, avatar, avatar_color, bio, system_prompt, model_id,
    auto_memory_enabled, section_id, sort_order, pinned_order, is_pinned, is_default
)
SELECT
    u.id, 'Fairy', 'spark', 'emerald', '', '', NULL,
    true, NULL, 0, 0, true, true
FROM users u
WHERE u.status = 'active'
  AND NOT EXISTS (
      SELECT 1 FROM bots b
      WHERE b.user_id = u.id AND b.is_default = TRUE AND b.deleted_at IS NULL
  )
ON CONFLICT DO NOTHING;
