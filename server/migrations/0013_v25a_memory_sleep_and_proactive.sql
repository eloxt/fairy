-- Fairy V2.5-A: Memory Sleep Consolidation, Time Clues Freezing,
-- Silent Monitoring Schedules, and One-Shot Scheduled Sends.
-- Strictly zero new PostgreSQL extensions and 100% idempotent.

-- 1. 用户默认时区（供夜间睡眠整理按用户本地自然日 03:00 调度）
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS timezone TEXT NOT NULL DEFAULT 'Asia/Shanghai';

-- 2. 消息发送时区与冻结时间线索（不改写用户原始正文）
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS sent_timezone TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS time_clues JSONB NOT NULL DEFAULT '[]'::jsonb;

-- 3. 记忆归档来源追踪（归档只降 tier='cold'，绝不物理硬删，支持一键撤销）
ALTER TABLE memories
    ADD COLUMN IF NOT EXISTS archived_reason TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS merged_into_id UUID NULL REFERENCES memories(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS sleep_run_id UUID NULL;

ALTER TABLE memories DROP CONSTRAINT IF EXISTS memories_archived_reason_check;
ALTER TABLE memories
    ADD CONSTRAINT memories_archived_reason_check
    CHECK (archived_reason IN ('', 'exact_dup', 'expired', 'similarity_merge', 'llm_synthesis', 'budget_evict'));

CREATE INDEX IF NOT EXISTS idx_memories_user_sleep_candidates
    ON memories (user_id, bot_id, tier, status, is_pinned)
    WHERE status = 'active';

-- 4. 扩展 memory_revisions 以支持睡眠整理批量审计与一键撤销
ALTER TABLE memory_revisions
    ADD COLUMN IF NOT EXISTS batch_id UUID NULL;

CREATE INDEX IF NOT EXISTS idx_memory_revisions_batch
    ON memory_revisions (user_id, batch_id)
    WHERE batch_id IS NOT NULL;

ALTER TABLE memory_revisions DROP CONSTRAINT IF EXISTS memory_revisions_action_check;
ALTER TABLE memory_revisions
    ADD CONSTRAINT memory_revisions_action_check
    CHECK (action IN ('create', 'update', 'delete', 'archive', 'restore', 'forget', 'revert', 'sleep_archive', 'sleep_merge'));

ALTER TABLE memory_revisions DROP CONSTRAINT IF EXISTS memory_revisions_actor_check;
ALTER TABLE memory_revisions
    ADD CONSTRAINT memory_revisions_actor_check
    CHECK (actor IN ('user', 'assistant_tool', 'async_worker', 'sleep_consolidator'));

-- 5. 每日睡眠整理运行记录表（严格按 user_id 隔离 + 单用户并发互斥索引）
CREATE TABLE IF NOT EXISTS memory_sleep_runs (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    run_date            DATE NOT NULL,
    timezone            TEXT NOT NULL DEFAULT 'Asia/Shanghai',
    trigger             TEXT NOT NULL DEFAULT 'scheduled'
                        CHECK (trigger IN ('scheduled', 'manual')),
    status              TEXT NOT NULL DEFAULT 'running'
                        CHECK (status IN ('running', 'completed', 'failed', 'cancelled')),
    examined_count      INT NOT NULL DEFAULT 0,
    archived_exact      INT NOT NULL DEFAULT 0,
    archived_expired    INT NOT NULL DEFAULT 0,
    archived_similarity INT NOT NULL DEFAULT 0,
    archived_llm        INT NOT NULL DEFAULT 0,
    synthesized_count   INT NOT NULL DEFAULT 0,
    llm_calls           INT NOT NULL DEFAULT 0,
    input_tokens        INT NOT NULL DEFAULT 0,
    output_tokens       INT NOT NULL DEFAULT 0,
    cost_usd_micros     BIGINT NOT NULL DEFAULT 0,
    error_message       TEXT NOT NULL DEFAULT '',
    started_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    heartbeat_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at         TIMESTAMPTZ NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 强不变量：同一用户同一时刻最多 1 个 running 睡眠整理任务（PG 级分布式防重）
CREATE UNIQUE INDEX IF NOT EXISTS uq_memory_sleep_runs_user_running
    ON memory_sleep_runs (user_id)
    WHERE status = 'running';

CREATE INDEX IF NOT EXISTS idx_memory_sleep_runs_user_date
    ON memory_sleep_runs (user_id, run_date DESC, started_at DESC);

CREATE INDEX IF NOT EXISTS idx_memory_sleep_runs_running_heartbeat
    ON memory_sleep_runs (status, heartbeat_at ASC)
    WHERE status = 'running';

-- 6. 监控型定时任务「无异常静默不打扰」字段与最近巡检状态
ALTER TABLE schedules
    ADD COLUMN IF NOT EXISTS silent_if_no_change BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS last_check_status TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_checked_at TIMESTAMPTZ NULL;

ALTER TABLE schedules DROP CONSTRAINT IF EXISTS schedules_last_check_status_check;
ALTER TABLE schedules
    ADD CONSTRAINT schedules_last_check_status_check
    CHECK (last_check_status IN ('', 'normal', 'alerted', 'failed'));

ALTER TABLE schedule_runs DROP CONSTRAINT IF EXISTS schedule_runs_status_check;
ALTER TABLE schedule_runs
    ADD CONSTRAINT schedule_runs_status_check
    CHECK (status IN (
        'pending', 'queued', 'running', 'succeeded', 'silent_no_output',
        'awaiting_approval', 'failed', 'skipped', 'skipped_missed', 'late_noticed'
    ));

-- 7. 每 Bot 轻量一次性定时发送 / 遇限自动续发表（强约束每 Bot 至多 1 条待发）
CREATE TABLE IF NOT EXISTS bot_scheduled_sends (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bot_id          UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    content         TEXT NOT NULL,
    send_at         TIMESTAMPTZ NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'holding', 'dispatching', 'sent', 'canceled', 'failed')),
    source          TEXT NOT NULL DEFAULT 'manual'
                    CHECK (source IN ('manual', 'rate_limit_resume')),
    attempts        INT NOT NULL DEFAULT 0,
    next_retry_at   TIMESTAMPTZ NULL,
    sent_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE bot_scheduled_sends DROP CONSTRAINT IF EXISTS bot_scheduled_sends_status_check;
ALTER TABLE bot_scheduled_sends
    ADD CONSTRAINT bot_scheduled_sends_status_check
    CHECK (status IN ('pending', 'holding', 'dispatching', 'sent', 'canceled', 'failed'));

-- 强不变量：每条 (user_id, bot_id) 时间线最多挂 1 条 pending/holding 定时发送
CREATE UNIQUE INDEX IF NOT EXISTS uq_bot_scheduled_sends_active
    ON bot_scheduled_sends (user_id, bot_id)
    WHERE status IN ('pending', 'holding');

CREATE INDEX IF NOT EXISTS idx_bot_scheduled_sends_due
    ON bot_scheduled_sends (status, COALESCE(next_retry_at, send_at) ASC)
    WHERE status IN ('pending', 'holding');

-- 8. system_settings 新增睡眠整理策略（默认开启）
INSERT INTO system_settings (key, value_json)
VALUES (
    'memory_sleep_policy',
    '{
      "enabled": true,
      "daily_time": "03:00",
      "temporary_grace_days": 7,
      "similarity_merge_threshold": 0.95,
      "llm_merge_low": 0.75,
      "llm_batch_size": 20,
      "max_cluster_size": 50,
      "max_llm_calls_per_user_run": 10,
      "max_users_per_tick": 20,
      "consecutive_fail_backoff": 3
    }'::jsonb
)
ON CONFLICT (key) DO NOTHING;

-- 9. 扩展 usage_ledger / bg_jobs / sync_events 枚举约束
ALTER TABLE usage_ledger DROP CONSTRAINT IF EXISTS usage_ledger_call_type_check;
ALTER TABLE usage_ledger
    ADD CONSTRAINT usage_ledger_call_type_check
    CHECK (call_type IN ('chat_main', 'memory_extract', 'context_compact', 'memory_embedding', 'scheduled_run', 'tool_search', 'memory_sleep'));

ALTER TABLE bg_jobs DROP CONSTRAINT IF EXISTS bg_jobs_kind_check;
ALTER TABLE bg_jobs
    ADD CONSTRAINT bg_jobs_kind_check
    CHECK (kind IN ('memory_extract', 'topic_compact', 'memory_embed', 'ttl_sweep', 'attachment_gc', 'approval_expire', 'overflow_gc', 'memory_sleep_sweep', 'memory_sleep_user'));

ALTER TABLE sync_events DROP CONSTRAINT IF EXISTS sync_events_entity_type_check;
ALTER TABLE sync_events
    ADD CONSTRAINT sync_events_entity_type_check
    CHECK (entity_type IN ('bot', 'bot_section', 'message', 'memory', 'blocklist', 'user_state', 'connection', 'approval', 'question', 'schedule', 'scheduled_send'));
