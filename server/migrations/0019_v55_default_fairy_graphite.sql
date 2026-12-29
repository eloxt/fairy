-- Fairy V5.5: Monochrome default palette for protected 'Fairy' assistant and dynamic OAuth connector defaults.
-- Strictly idempotent, transaction-safe, zero new PostgreSQL extensions.

ALTER TABLE bots
    ALTER COLUMN avatar_color SET DEFAULT 'graphite';

ALTER TABLE oauth_connector_apps
    ALTER COLUMN color SET DEFAULT 'graphite';

UPDATE bots
SET avatar_color = 'graphite',
    updated_at   = now()
WHERE is_default = TRUE
  AND deleted_at IS NULL
  AND avatar_color = 'emerald';
