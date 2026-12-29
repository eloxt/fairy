-- Fairy V2.18: Migrate web_search_config strictly to Exa Search (POST /search).
-- Idempotent, zero new tables, zero new PostgreSQL extensions, transaction-safe.

-- 1) Ensure key exists for databases where web_search_config was never seeded or manually deleted.
INSERT INTO system_settings (key, value_json, updated_at)
VALUES (
    'web_search_config',
    jsonb_build_object(
        'enabled', false,
        'provider', 'exa',
        'base_url', '',
        'api_key_enc', '',
        'search_type', 'auto',
        'content_mode', 'highlights',
        'num_results', 5,
        'max_characters', 2000,
        'max_age_hours', -1,
        'timeout_seconds', 15
    ),
    now()
)
ON CONFLICT (key) DO NOTHING;

-- 2) Smoothly reset any legacy non-Exa configuration to a clean disabled Exa default,
--    wiping incompatible api_key_enc and legacy base_url.
UPDATE system_settings
SET value_json = jsonb_build_object(
        'enabled', false,
        'provider', 'exa',
        'base_url', '',
        'api_key_enc', '',
        'search_type', 'auto',
        'content_mode', 'highlights',
        'num_results', 5,
        'max_characters', 2000,
        'max_age_hours', -1,
        'timeout_seconds', 15
    ),
    updated_at = now()
WHERE key = 'web_search_config'
  AND (
      jsonb_typeof(value_json) <> 'object'
      OR COALESCE(lower(trim(value_json->>'provider')), '') <> 'exa'
  );

-- 3) For already-migrated or pre-configured Exa rows, idempotently backfill missing V2.18 keys
--    without overwriting existing admin values (especially enabled / api_key_enc / base_url).
UPDATE system_settings
SET value_json = (
        jsonb_build_object(
            'enabled', false,
            'provider', 'exa',
            'base_url', '',
            'api_key_enc', '',
            'search_type', 'auto',
            'content_mode', 'highlights',
            'num_results', 5,
            'max_characters', 2000,
            'max_age_hours', -1,
            'timeout_seconds', 15
        ) || value_json
    ) || jsonb_build_object('provider', 'exa'),
    updated_at = now()
WHERE key = 'web_search_config'
  AND jsonb_typeof(value_json) = 'object'
  AND COALESCE(lower(trim(value_json->>'provider')), '') = 'exa'
  AND NOT (
      value_json ?& ARRAY[
          'enabled',
          'provider',
          'base_url',
          'api_key_enc',
          'search_type',
          'content_mode',
          'num_results',
          'max_characters',
          'max_age_hours',
          'timeout_seconds'
      ]
      AND value_json->>'provider' = 'exa'
  );
