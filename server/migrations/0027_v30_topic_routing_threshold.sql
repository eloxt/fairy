-- 0027_v30_topic_routing_threshold.sql
-- Fairy V3.0: Raise the legacy idle topic routing default from 0.5 to 0.7.
-- This only touches the old default value and is safe to rerun.

UPDATE system_settings
SET value_json = jsonb_set(value_json, '{decision_related_threshold}', '0.7'::jsonb),
    updated_at = now()
WHERE key = 'idle_topic_routing_policy'
  AND jsonb_typeof(value_json) = 'object'
  AND value_json->>'decision_related_threshold' = '0.5';
