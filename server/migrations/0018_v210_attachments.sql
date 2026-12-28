-- Fairy V2.10: Lightweight attachment metadata, text encoding hint, and S3 bucket provenance.
-- Strictly incremental, extension-free, transaction-safe, all constraints scoped to current_schema().

ALTER TABLE attachments
    ADD COLUMN IF NOT EXISTS is_encrypted BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS exif_oriented BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS text_encoding TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS storage_bucket TEXT NOT NULL DEFAULT '';

ALTER TABLE attachment_blob_gc
    ADD COLUMN IF NOT EXISTS storage_bucket TEXT NOT NULL DEFAULT '';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE c.conname = 'chk_attachments_text_encoding'
          AND t.relname = 'attachments'
          AND n.nspname = current_schema()
    ) THEN
        ALTER TABLE attachments
            ADD CONSTRAINT chk_attachments_text_encoding
            CHECK (text_encoding IN ('', 'utf-8', 'utf-16le', 'utf-16be', 'gb18030'));
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE c.conname = 'chk_attachments_storage_driver_v210'
          AND t.relname = 'attachments'
          AND n.nspname = current_schema()
    ) THEN
        ALTER TABLE attachments
            ADD CONSTRAINT chk_attachments_storage_driver_v210
            CHECK (storage_driver IN ('local', 's3', 'memory'));
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE c.conname = 'chk_attachments_s3_bucket_nonempty'
          AND t.relname = 'attachments'
          AND n.nspname = current_schema()
    ) THEN
        ALTER TABLE attachments
            ADD CONSTRAINT chk_attachments_s3_bucket_nonempty
            CHECK (storage_driver <> 's3' OR storage_bucket <> '');
    END IF;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE c.conname = 'chk_attachment_blob_gc_s3_bucket_nonempty'
          AND t.relname = 'attachment_blob_gc'
          AND n.nspname = current_schema()
    ) THEN
        ALTER TABLE attachment_blob_gc
            ADD CONSTRAINT chk_attachment_blob_gc_s3_bucket_nonempty
            CHECK (storage_driver <> 's3' OR storage_bucket <> '');
    END IF;
END $$;

CREATE INDEX IF NOT EXISTS idx_attachment_blob_gc_driver_due
    ON attachment_blob_gc (storage_driver, delete_after);
