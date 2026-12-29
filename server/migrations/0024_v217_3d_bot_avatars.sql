-- Fairy V2.17: 3D Volumetric Dual-Eye Bot Avatars
-- Strictly incremental, idempotent, zero new PostgreSQL extensions, transaction-safe.
-- Scope: ONLY updates bots.avatar (and its column default).
-- Explicitly DOES NOT modify oauth_connector_apps.icon (preserved on 16 flat scene icons).

-- 1. Update bots.avatar default from legacy 'spark' to V2.17 'clover' using current_schema().
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'bots'
          AND column_name = 'avatar'
    ) THEN
        ALTER TABLE bots ALTER COLUMN avatar SET DEFAULT 'clover';
    END IF;
END $$;

-- 2. Deterministically and surjectively migrate legacy 16 flat icon values (plus 'sparkles'/empty/unknown)
--    and canonicalize any uppercase or whitespace-padded valid 14-shape IDs on bots.avatar (PRD §3.3).
--    Rows already holding an exact canonical lowercase 14-shape ID are untouched so re-running is a no-op.
UPDATE bots
SET avatar = CASE LOWER(BTRIM(COALESCE(avatar, '')))
        -- Canonical 14 V2.17 3D shapes (normalizes uppercase / leading-trailing whitespace)
        WHEN 'blob'      THEN 'blob'
        WHEN 'cloud'     THEN 'cloud'
        WHEN 'square'    THEN 'square'
        WHEN 'sparkle'   THEN 'sparkle'
        WHEN 'clover'    THEN 'clover'
        WHEN 'heart'     THEN 'heart'
        WHEN 'flower'    THEN 'flower'
        WHEN 'teardrop'  THEN 'teardrop'
        WHEN 'tablet'    THEN 'tablet'
        WHEN 'wedge'     THEN 'wedge'
        WHEN 'house'     THEN 'house'
        WHEN 'star'      THEN 'star'
        WHEN 'hex'       THEN 'hex'
        WHEN 'gem'       THEN 'gem'
        -- Legacy 16 flat icons (plus historical 'sparkles')
        WHEN 'spark'     THEN 'clover'
        WHEN 'sparkles'  THEN 'clover'
        WHEN 'terminal'  THEN 'square'
        WHEN 'feather'   THEN 'flower'
        WHEN 'book'      THEN 'teardrop'
        WHEN 'compass'   THEN 'sparkle'
        WHEN 'bolt'      THEN 'star'
        WHEN 'coffee'    THEN 'blob'
        WHEN 'bulb'      THEN 'cloud'
        WHEN 'globe'     THEN 'tablet'
        WHEN 'calendar'  THEN 'house'
        WHEN 'chart'     THEN 'hex'
        WHEN 'wallet'    THEN 'wedge'
        WHEN 'plane'     THEN 'cloud'
        WHEN 'music'     THEN 'star'
        WHEN 'briefcase' THEN 'gem'
        ELSE 'clover'
    END,
    updated_at = now()
WHERE avatar IS NULL
   OR avatar NOT IN (
       'blob', 'cloud', 'square', 'sparkle', 'clover', 'heart', 'flower',
       'teardrop', 'tablet', 'wedge', 'house', 'star', 'hex', 'gem'
   );
