-- Fairy V2.1: Multimodal attachments, model vision capability, and orphan attachment GC job.
-- Note: Relies exclusively on existing extensions (pgcrypto); introduces zero new superuser extensions.

-- 1. Add supports_vision to models (auto-populated from models.dev modalities, admin-overridable).
ALTER TABLE models
    ADD COLUMN IF NOT EXISTS supports_vision BOOLEAN NOT NULL DEFAULT false;

-- Best-effort idempotent backfill for existing known vision-capable chat models.
UPDATE models
SET supports_vision = true,
    updated_at = now()
WHERE provider <> 'embedding'
  AND supports_vision = false
  AND (
      lower(provider_model_id) LIKE '%claude-3%'
      OR lower(provider_model_id) LIKE '%claude-sonnet-4%'
      OR lower(provider_model_id) LIKE '%claude-opus-4%'
      OR lower(provider_model_id) LIKE '%claude-haiku-4%'
      OR lower(provider_model_id) LIKE '%gpt-4o%'
      OR lower(provider_model_id) LIKE '%gpt-4.1%'
      OR lower(provider_model_id) LIKE '%gpt-5%'
      OR lower(provider_model_id) LIKE '%gemini-1.5%'
      OR lower(provider_model_id) LIKE '%gemini-2%'
      OR lower(provider_model_id) LIKE '%gemini-3%'
      OR lower(provider_model_id) LIKE '%-vl%'
      OR lower(provider_model_id) LIKE '%vision%'
  );

-- 2. Attachments table (strictly scoped by user_id & bot_id; cascade on bot/user delete).
CREATE TABLE IF NOT EXISTS attachments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    sort_order INT NOT NULL DEFAULT 0,
    kind TEXT NOT NULL CHECK (kind IN ('image', 'document')),
    filename TEXT NOT NULL,
    mime_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL CHECK (size_bytes > 0 AND size_bytes <= 20971520),
    sha256 TEXT NOT NULL,
    storage_driver TEXT NOT NULL DEFAULT 'local',
    storage_key TEXT NOT NULL,
    width INT NULL CHECK (width IS NULL OR (width > 0 AND width <= 8192)),
    height INT NULL CHECK (height IS NULL OR (height > 0 AND height <= 8192)),
    page_count INT NULL CHECK (page_count IS NULL OR page_count >= 0),
    thumb_mime_type TEXT NULL CHECK (thumb_mime_type IS NULL OR thumb_mime_type IN ('image/jpeg', 'image/png')),
    thumb_data BYTEA NULL CHECK (thumb_data IS NULL OR octet_length(thumb_data) <= 131072),
    extracted_text TEXT NOT NULL DEFAULT '',
    extracted_truncated BOOLEAN NOT NULL DEFAULT false,
    extracted_token_count INT NOT NULL DEFAULT 0,
    summary_placeholder TEXT NOT NULL DEFAULT '',
    is_scanned_pdf BOOLEAN NOT NULL DEFAULT false,
    scanned_page_keys JSONB NOT NULL DEFAULT '[]'::jsonb,
    parse_warning TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'attached', 'deleting')),
    expires_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_attachments_user_bot_msg
    ON attachments (user_id, bot_id, message_id, sort_order ASC)
    WHERE message_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_attachments_pending_gc
    ON attachments (status, expires_at ASC)
    WHERE status IN ('pending', 'deleting');

CREATE INDEX IF NOT EXISTS idx_attachments_bot_cleanup
    ON attachments (bot_id, id);

-- 3. Orphan blob deletion queue so physical files are reliably removed even after CASCADE deletes.
CREATE TABLE IF NOT EXISTS attachment_blob_gc (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    storage_driver TEXT NOT NULL,
    storage_key TEXT NOT NULL,
    delete_after TIMESTAMPTZ NOT NULL DEFAULT now(),
    attempts INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_attachment_blob_gc_due
    ON attachment_blob_gc (delete_after ASC);

-- 4. Extend bg_jobs kind constraint for periodic attachment_gc.
ALTER TABLE bg_jobs
    DROP CONSTRAINT IF EXISTS bg_jobs_kind_check;

ALTER TABLE bg_jobs
    ADD CONSTRAINT bg_jobs_kind_check
    CHECK (kind IN ('memory_extract', 'topic_compact', 'memory_embed', 'ttl_sweep', 'attachment_gc'));
