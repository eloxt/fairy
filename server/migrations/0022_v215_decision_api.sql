-- =============================================================================
-- Fairy V2.15: Dedicated Decision API Configuration & Legacy Slot Cleanup
-- Zero new tables, zero DDL locks, zero new PostgreSQL extensions, 100% idempotent.
-- =============================================================================

-- Part 1: Idempotently backfill decision_related_threshold = 0.5 into
--         system_settings['idle_topic_routing_policy'] without overriding explicit values.
UPDATE system_settings
SET value_json = value_json || '{"decision_related_threshold": 0.5}'::jsonb,
    updated_at = now()
WHERE key = 'idle_topic_routing_policy'
  AND jsonb_typeof(value_json) = 'object'
  AND NOT (value_json ? 'decision_related_threshold');

-- Part 2: Idempotently remove deprecated V2.12 decision_model_id setting key.
DELETE FROM system_settings
WHERE key = 'decision_model_id';
