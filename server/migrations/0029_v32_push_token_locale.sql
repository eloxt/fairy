-- 0029_v32_push_token_locale.sql
-- Fairy V3.2: Per-device push notification locale for bilingual APNs/FCM delivery.
-- Lock-free metadata-only ADD COLUMN in PostgreSQL 11+, 100% idempotent.

ALTER TABLE user_push_tokens
    ADD COLUMN IF NOT EXISTS locale TEXT NOT NULL DEFAULT '';
