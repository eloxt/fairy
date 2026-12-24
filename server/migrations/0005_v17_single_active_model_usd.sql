-- Fairy V1.7 (V4.6): Single active main chat model constraint, smooth multi-enabled migration,
-- decoupled background task model references, and USD-only unification (deprecating exchange rate).
-- Idempotent migration safe for both fresh installs and existing PG16 databases.

-- 1. Never delete any saved models or encrypted API keys.
-- First demote legacy embedding rows from default status so partial unique indexes never collide.
UPDATE models
SET is_default = false,
    updated_at = now()
WHERE provider = 'embedding'
  AND is_default = true;

-- 2. Smoothly normalize existing chat models so at most ONE chat model is enabled & default.
-- Winner priority:
--   0) enabled model explicitly referenced by system_settings['default_chat_model_id']
--   1) currently default & enabled chat model
--   2) earliest created enabled chat model
--   3) disabled fallback referenced by system_settings['default_chat_model_id']
--   4) disabled fallback with is_default = true
--   5) earliest created chat model
-- Step 2a: Demote all non-winning chat models first to avoid mid-statement unique index collision.
WITH winner AS (
    SELECT m.id
    FROM models m
    WHERE m.provider <> 'embedding'
    ORDER BY
        CASE
            WHEN m.is_enabled = true AND EXISTS (
                SELECT 1
                FROM system_settings s
                WHERE s.key = 'default_chat_model_id'
                  AND jsonb_typeof(s.value_json) = 'string'
                  AND trim(both '"' from s.value_json::text) = m.id::text
            ) THEN 0
            WHEN m.is_default = true AND m.is_enabled = true THEN 1
            WHEN m.is_enabled = true THEN 2
            WHEN EXISTS (
                SELECT 1
                FROM system_settings s
                WHERE s.key = 'default_chat_model_id'
                  AND jsonb_typeof(s.value_json) = 'string'
                  AND trim(both '"' from s.value_json::text) = m.id::text
            ) THEN 3
            WHEN m.is_default = true THEN 4
            ELSE 5
        END ASC,
        m.created_at ASC,
        m.id ASC
    LIMIT 1
)
UPDATE models
SET is_enabled = false,
    is_default = false,
    updated_at = now()
WHERE provider <> 'embedding'
  AND id NOT IN (SELECT id FROM winner)
  AND (is_enabled = true OR is_default = true);

-- Step 2b: Promote the single winner (if any chat model exists) to is_enabled = true, is_default = true.
WITH winner AS (
    SELECT m.id
    FROM models m
    WHERE m.provider <> 'embedding'
    ORDER BY
        CASE
            WHEN m.is_enabled = true AND EXISTS (
                SELECT 1
                FROM system_settings s
                WHERE s.key = 'default_chat_model_id'
                  AND jsonb_typeof(s.value_json) = 'string'
                  AND trim(both '"' from s.value_json::text) = m.id::text
            ) THEN 0
            WHEN m.is_default = true AND m.is_enabled = true THEN 1
            WHEN m.is_enabled = true THEN 2
            WHEN EXISTS (
                SELECT 1
                FROM system_settings s
                WHERE s.key = 'default_chat_model_id'
                  AND jsonb_typeof(s.value_json) = 'string'
                  AND trim(both '"' from s.value_json::text) = m.id::text
            ) THEN 3
            WHEN m.is_default = true THEN 4
            ELSE 5
        END ASC,
        m.created_at ASC,
        m.id ASC
    LIMIT 1
)
UPDATE models
SET is_enabled = true,
    is_default = true,
    updated_at = now()
WHERE id IN (SELECT id FROM winner)
  AND (is_enabled = false OR is_default = false);

-- 3. Synchronize system_settings['default_chat_model_id'] with the single active chat model.
INSERT INTO system_settings (key, value_json, updated_at)
SELECT 'default_chat_model_id', to_jsonb(id::text), now()
FROM models
WHERE is_enabled = true
  AND provider <> 'embedding'
LIMIT 1
ON CONFLICT (key) DO UPDATE
    SET value_json = EXCLUDED.value_json,
        updated_at = now();

-- 4. Database-level partial unique index enforcing at most ONE enabled chat model at any time.
-- Background models (extract_model_id / context_compact_model_id in system_settings) may reference
-- empty string / NULL (= follow active main chat model) or ANY saved chat model regardless of is_enabled.
CREATE UNIQUE INDEX IF NOT EXISTS idx_models_single_enabled
    ON models ((true))
    WHERE is_enabled = true AND provider <> 'embedding';

-- 5. Deprecate legacy exchange rate entries in system_settings (all usage and billing are unified in USD).
DELETE FROM system_settings
WHERE key IN ('usd_to_cny_rate', 'usd_to_cny', 'exchange_rate');
