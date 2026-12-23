-- Persist per-bot asynchronous memory extraction cursor across restarts (P1-6)
ALTER TABLE bots ADD COLUMN IF NOT EXISTS last_extracted_seq BIGINT NOT NULL DEFAULT 0;
