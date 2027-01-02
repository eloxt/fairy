package migrations

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedV1MigrationContainsAllSchemaObjects(t *testing.T) {
	raw, err := Files.ReadFile("0001_v1_schema.sql")
	if err != nil {
		t.Fatalf("read 0001_v1_schema.sql: %v", err)
	}
	sql := string(raw)

	required := []string{
		"CREATE EXTENSION IF NOT EXISTS pgcrypto",
		"CREATE EXTENSION IF NOT EXISTS citext",
		"CREATE EXTENSION IF NOT EXISTS pg_trgm",
		"CREATE EXTENSION IF NOT EXISTS vector",
		"CREATE TABLE IF NOT EXISTS users",
		"CREATE TABLE IF NOT EXISTS user_sessions",
		"CREATE TABLE IF NOT EXISTS password_reset_codes",
		"CREATE TABLE IF NOT EXISTS models",
		"CREATE TABLE IF NOT EXISTS system_settings",
		"CREATE TABLE IF NOT EXISTS bots",
		"CREATE TABLE IF NOT EXISTS topic_segments",
		"CREATE TABLE IF NOT EXISTS messages",
		"CREATE TABLE IF NOT EXISTS memories",
		"CREATE TABLE IF NOT EXISTS memory_revisions",
		"CREATE TABLE IF NOT EXISTS memory_blocklist",
		"CREATE TABLE IF NOT EXISTS usage_ledger",
		"CREATE TABLE IF NOT EXISTS sync_events",
		"CREATE TABLE IF NOT EXISTS bg_jobs",
		"USING hnsw (embedding vector_cosine_ops)",
		"gin_trgm_ops",
		"to_tsvector('simple'",
		"uq_messages_bot_seq",
		"uq_messages_bot_client_msg_id",
		"idx_bg_jobs_active_dedupe",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0001_v1_schema.sql missing expected DDL fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0002BotExtractCursor(t *testing.T) {
	raw, err := Files.ReadFile("0002_bot_extract_cursor.sql")
	if err != nil {
		t.Fatalf("read 0002_bot_extract_cursor.sql: %v", err)
	}
	if !strings.Contains(string(raw), "last_extracted_seq") {
		t.Fatalf("expected last_extracted_seq in 0002_bot_extract_cursor.sql")
	}
}

func TestEmbeddedMigration0003BotAvatarColor(t *testing.T) {
	raw, err := Files.ReadFile("0003_v15_bot_avatar_color.sql")
	if err != nil {
		t.Fatalf("read 0003_v15_bot_avatar_color.sql: %v", err)
	}
	sql := string(raw)
	required := []string{
		"ADD COLUMN IF NOT EXISTS avatar_color TEXT NOT NULL DEFAULT 'emerald'",
		"SET avatar = 'spark'",
		"SET avatar_color = 'emerald'",
		"'briefcase'",
		"avatar_color NOT IN",
		"'graphite'",
		"'slate'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0003_v15_bot_avatar_color.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0004BotSections(t *testing.T) {
	raw, err := Files.ReadFile("0004_v16_bot_sections.sql")
	if err != nil {
		t.Fatalf("read 0004_v16_bot_sections.sql: %v", err)
	}
	sql := string(raw)
	required := []string{
		"CREATE TABLE IF NOT EXISTS bot_sections",
		"REFERENCES users(id) ON DELETE CASCADE",
		"idx_bot_sections_user_sort",
		"ADD COLUMN IF NOT EXISTS section_id UUID NULL REFERENCES bot_sections(id) ON DELETE SET NULL",
		"ADD COLUMN IF NOT EXISTS sort_order INT NOT NULL DEFAULT 0",
		"ADD COLUMN IF NOT EXISTS pinned_order INT NOT NULL DEFAULT 0",
		"idx_bots_user_section_sort",
		"idx_bots_user_pinned_sort",
		"'bot_section'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0004_v16_bot_sections.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0005SingleActiveModelUSD(t *testing.T) {
	raw, err := Files.ReadFile("0005_v17_single_active_model_usd.sql")
	if err != nil {
		t.Fatalf("read 0005_v17_single_active_model_usd.sql: %v", err)
	}
	sql := string(raw)
	required := []string{
		"default_chat_model_id",
		"WHEN m.is_enabled = true AND EXISTS (",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_models_single_enabled",
		"WHERE is_enabled = true AND provider <> 'embedding'",
		"DELETE FROM system_settings",
		"'usd_to_cny_rate'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0005_v17_single_active_model_usd.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0006UserAvatar(t *testing.T) {
	raw, err := Files.ReadFile("0006_v18_user_avatar.sql")
	if err != nil {
		t.Fatalf("read 0006_v18_user_avatar.sql: %v", err)
	}
	sql := string(raw)
	required := []string{
		"ADD COLUMN IF NOT EXISTS avatar_updated_at TIMESTAMPTZ NULL",
		"CREATE TABLE IF NOT EXISTS user_avatars",
		"REFERENCES users(id) ON DELETE CASCADE",
		"image/png",
		"image/jpeg",
		"image/webp",
		"2097152",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_user_single_default",
		"ON bots (user_id)",
		"WHERE is_default = true AND deleted_at IS NULL",
		"ON CONFLICT DO NOTHING",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0006_v18_user_avatar.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0007V21Attachments(t *testing.T) {
	raw, err := Files.ReadFile("0007_v21_attachments.sql")
	if err != nil {
		t.Fatalf("read 0007_v21_attachments.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0007_v21_attachments.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"ADD COLUMN IF NOT EXISTS supports_vision BOOLEAN NOT NULL DEFAULT false",
		"CREATE TABLE IF NOT EXISTS attachments",
		"REFERENCES users(id) ON DELETE CASCADE",
		"REFERENCES bots(id) ON DELETE CASCADE",
		"REFERENCES messages(id) ON DELETE SET NULL",
		"20971520",
		"131072",
		"idx_attachments_user_bot_msg",
		"idx_attachments_pending_gc",
		"idx_attachments_bot_cleanup",
		"CREATE TABLE IF NOT EXISTS attachment_blob_gc",
		"idx_attachment_blob_gc_due",
		"'attachment_gc'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0007_v21_attachments.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0008V22ConnectorsMCPApprovals(t *testing.T) {
	raw, err := Files.ReadFile("0008_v22_connectors_mcp_approvals.sql")
	if err != nil {
		t.Fatalf("read 0008_v22_connectors_mcp_approvals.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0008_v22_connectors_mcp_approvals.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"CREATE TABLE IF NOT EXISTS oauth_apps",
		"CREATE TABLE IF NOT EXISTS oauth_states",
		"CREATE TABLE IF NOT EXISTS user_oauth_connections",
		"uq_user_oauth_connector",
		"'google_calendar'",
		"'google_gmail'",
		"CREATE TABLE IF NOT EXISTS mcp_servers",
		"chk_mcp_scope_owner",
		"CREATE TABLE IF NOT EXISTS user_mcp_preferences",
		"CREATE TABLE IF NOT EXISTS bot_connector_overrides",
		"CREATE TABLE IF NOT EXISTS tool_approvals",
		"operation_id UUID NOT NULL UNIQUE",
		"'awaiting_approval'",
		"'connection'",
		"'approval'",
		"'approval_expire'",
		"'personal_mcp_policy'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0008_v22_connectors_mcp_approvals.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0009V23Schedules(t *testing.T) {
	raw, err := Files.ReadFile("0009_v23_schedules.sql")
	if err != nil {
		t.Fatalf("read 0009_v23_schedules.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0009_v23_schedules.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"CREATE TABLE IF NOT EXISTS schedules",
		"REFERENCES users(id) ON DELETE CASCADE",
		"REFERENCES bots(id) ON DELETE CASCADE",
		"'once', 'daily', 'weekdays', 'weekly', 'monthly'",
		"consecutive_failures",
		"pause_reason",
		"idx_schedules_due",
		"idx_schedules_user_bot_status",
		"CREATE TABLE IF NOT EXISTS schedule_runs",
		"CONSTRAINT uq_schedule_runs_window UNIQUE (schedule_id, window_key)",
		"'late_noticed'",
		"'skipped'",
		"retry_after",
		"idx_schedule_runs_queued",
		"'schedule_policy'",
		`"max_active_per_user":20`,
		`"once_late_notice_max_hours":24`,
		"'scheduled_run'",
		"'schedule'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0009_v23_schedules.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0010V24AToolsEngine(t *testing.T) {
	raw, err := Files.ReadFile("0010_v24a_tools_engine.sql")
	if err != nil {
		t.Fatalf("read 0010_v24a_tools_engine.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0010_v24a_tools_engine.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"ADD COLUMN IF NOT EXISTS loaded_tools JSONB NOT NULL DEFAULT '[]'::jsonb",
		"ADD COLUMN IF NOT EXISTS tool_outputs_cleared_through BIGINT NOT NULL DEFAULT 0",
		"ADD COLUMN IF NOT EXISTS tool_traces JSONB NOT NULL DEFAULT '[]'::jsonb",
		"ADD COLUMN IF NOT EXISTS citations JSONB NOT NULL DEFAULT '[]'::jsonb",
		"CREATE TABLE IF NOT EXISTS tool_overflow_blobs",
		"PRIMARY KEY (user_id, ref_id)",
		"idx_tool_overflow_user_lru",
		"idx_tool_overflow_expires",
		"ADD COLUMN IF NOT EXISTS decided_via TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS decided_by_message_id UUID NULL REFERENCES messages(id) ON DELETE SET NULL",
		"ADD COLUMN IF NOT EXISTS cancel_reason TEXT NOT NULL DEFAULT ''",
		"'superseded_by_verbal_edit'",
		"'web_search_config'",
		"'tool_search'",
		"'overflow_gc'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0010_v24a_tools_engine.sql missing expected fragment: %s", needle)
		}
	}
	if MigrationAdvisoryLockID == 0 {
		t.Fatal("expected non-zero MigrationAdvisoryLockID for OPS-5 advisory lock")
	}
}

func TestEmbeddedMigration0011V24BClientTools(t *testing.T) {
	raw, err := Files.ReadFile("0011_v24b_client_tools.sql")
	if err != nil {
		t.Fatalf("read 0011_v24b_client_tools.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0011_v24b_client_tools.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"ADD COLUMN IF NOT EXISTS ui_blocks JSONB NOT NULL DEFAULT '[]'::jsonb",
		"ADD COLUMN IF NOT EXISTS todo_items JSONB NOT NULL DEFAULT '[]'::jsonb",
		"ADD COLUMN IF NOT EXISTS allow_client_tools BOOLEAN NOT NULL DEFAULT true",
		"ADD COLUMN IF NOT EXISTS execution_target TEXT NOT NULL DEFAULT 'server'",
		"ADD COLUMN IF NOT EXISTS client_instance_id TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS diff_preview TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS reveal_path TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS ui_meta JSONB NOT NULL DEFAULT '{}'::jsonb",
		"tool_approvals_status_check",
		"'stopped'",
		"CREATE TABLE IF NOT EXISTS tool_questions",
		"continuation_state_enc",
		"'answered_by_message'",
		"idx_tool_questions_user_bot_pending",
		"messages_status_check",
		"'awaiting_question'",
		"sync_events_entity_type_check",
		"'question'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0011_v24b_client_tools.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0012DefaultFairyBot(t *testing.T) {
	raw, err := Files.ReadFile("0012_default_fairy_bot.sql")
	if err != nil {
		t.Fatalf("read 0012_default_fairy_bot.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0012_default_fairy_bot.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"ADD COLUMN IF NOT EXISTS is_default BOOLEAN NOT NULL DEFAULT FALSE",
		"WITH ranked_defaults AS (",
		"ROW_NUMBER() OVER (",
		"PARTITION BY user_id",
		"ORDER BY (LOWER(BTRIM(name)) = 'fairy') DESC, created_at ASC, id ASC",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_user_default",
		"ON bots (user_id)",
		"WHERE is_default = TRUE AND deleted_at IS NULL",
		"DROP INDEX IF EXISTS idx_bots_user_single_default",
		"LOWER(BTRIM(b.name)) = 'fairy'",
		"SELECT DISTINCT ON (b.user_id) b.id",
		"'Fairy', 'spark', 'emerald'",
		"allow_client_tools",
		"ON CONFLICT DO NOTHING",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0012_default_fairy_bot.sql missing expected fragment: %s", needle)
		}
	}
	dedupeIdx := strings.Index(sql, "WITH ranked_defaults AS (")
	uniqIdx := strings.Index(sql, "CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_user_default")
	dropIdx := strings.Index(sql, "DROP INDEX IF EXISTS idx_bots_user_single_default")
	if dedupeIdx < 0 || uniqIdx < 0 || dedupeIdx >= uniqIdx {
		t.Fatalf("0012_default_fairy_bot.sql must deduplicate active defaults before creating idx_bots_user_default")
	}
	if dropIdx <= uniqIdx {
		t.Fatalf("0012_default_fairy_bot.sql must drop idx_bots_user_single_default after creating idx_bots_user_default")
	}
}

func TestEmbeddedMigration0013V25AMemorySleepAndProactive(t *testing.T) {
	raw, err := Files.ReadFile("0013_v25a_memory_sleep_and_proactive.sql")
	if err != nil {
		t.Fatalf("read 0013_v25a_memory_sleep_and_proactive.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0013_v25a_memory_sleep_and_proactive.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"ADD COLUMN IF NOT EXISTS timezone TEXT NOT NULL DEFAULT 'Asia/Shanghai'",
		"ADD COLUMN IF NOT EXISTS sent_timezone TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS time_clues JSONB NOT NULL DEFAULT '[]'::jsonb",
		"ADD COLUMN IF NOT EXISTS archived_reason TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS merged_into_id UUID NULL REFERENCES memories(id) ON DELETE SET NULL",
		"ADD COLUMN IF NOT EXISTS sleep_run_id UUID NULL",
		"memories_archived_reason_check",
		"idx_memories_user_sleep_candidates",
		"ADD COLUMN IF NOT EXISTS batch_id UUID NULL",
		"idx_memory_revisions_batch",
		"'sleep_archive', 'sleep_merge'",
		"'sleep_consolidator'",
		"CREATE TABLE IF NOT EXISTS memory_sleep_runs",
		"uq_memory_sleep_runs_user_running",
		"idx_memory_sleep_runs_user_date",
		"idx_memory_sleep_runs_running_heartbeat",
		"ADD COLUMN IF NOT EXISTS silent_if_no_change BOOLEAN NOT NULL DEFAULT false",
		"ADD COLUMN IF NOT EXISTS last_check_status TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS last_checked_at TIMESTAMPTZ NULL",
		"schedules_last_check_status_check",
		"'silent_no_output'",
		"CREATE TABLE IF NOT EXISTS bot_scheduled_sends",
		"uq_bot_scheduled_sends_active",
		"idx_bot_scheduled_sends_due",
		"'memory_sleep_policy'",
		"ON CONFLICT (key) DO NOTHING",
		"'memory_sleep'",
		"'memory_sleep_sweep', 'memory_sleep_user'",
		"'scheduled_send'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0013_v25a_memory_sleep_and_proactive.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0014V26MCPStreamableOAuthSSRF(t *testing.T) {
	raw, err := Files.ReadFile("0014_v26_mcp_streamable_oauth_ssrf.sql")
	if err != nil {
		t.Fatalf("read 0014_v26_mcp_streamable_oauth_ssrf.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0014_v26_mcp_streamable_oauth_ssrf.sql must not introduce any CREATE EXTENSION statements")
	}
	required := []string{
		"ADD COLUMN IF NOT EXISTS allow_private_ip BOOLEAN NOT NULL DEFAULT FALSE",
		"WHERE transport = 'sse'",
		"已移除 SSE 连接方式，请确认服务端支持 Streamable HTTP 后重新测试并启用",
		"mcp_servers_transport_check",
		"CHECK (transport = 'streamable_http')",
		"column_name = 'connector_key'",
		"DROP TABLE IF EXISTS oauth_apps CASCADE",
		"DELETE FROM bot_connector_overrides",
		"'oauth:google_calendar'",
		"'oauth:google_all'",
		"UPDATE tool_approvals",
		"CREATE TABLE IF NOT EXISTS oauth_connector_apps",
		"icon                           TEXT        NOT NULL DEFAULT 'spark'",
		"color                          TEXT        NOT NULL DEFAULT 'emerald'",
		"CHECK (config_mode IN ('auto', 'manual'))",
		"CREATE TABLE IF NOT EXISTS user_oauth_connections",
		"discovered_tools_json",
		"tools_truncated",
		"UNIQUE (user_id, app_id)",
		"CREATE TABLE IF NOT EXISTS oauth_states",
		"nonce              TEXT        NOT NULL DEFAULT ''",
		"code_verifier_enc",
		"idx_oauth_states_expires_at",
		"table_schema = current_schema()",
		"resolved_issuer",
		"expected_issuer",
	}
	if strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0014_v26_mcp_streamable_oauth_ssrf.sql must use current_schema(), not hardcoded 'public'")
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0014_v26_mcp_streamable_oauth_ssrf.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0015V27ContextKVCache(t *testing.T) {
	raw, err := Files.ReadFile("0015_v27_context_kv_cache.sql")
	if err != nil {
		t.Fatalf("read 0015_v27_context_kv_cache.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CREATE EXTENSION") {
		t.Errorf("0015_v27_context_kv_cache.sql must not introduce any CREATE EXTENSION statements")
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0015_v27_context_kv_cache.sql must use current_schema(), not hardcoded 'public'")
	}
	required := []string{
		"CREATE TABLE IF NOT EXISTS message_turn_contexts",
		"message_id       UUID        PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE",
		"idx_message_turn_contexts_user_bot",
		"idx_message_turn_contexts_segment",
		"ADD COLUMN IF NOT EXISTS compacted_through_seq",
		"ADD COLUMN IF NOT EXISTS compaction_summary",
		"ADD COLUMN IF NOT EXISTS compaction_state",
		"ADD COLUMN IF NOT EXISTS compaction_count",
		"ADD COLUMN IF NOT EXISTS last_prompt_input_tokens",
		"ADD COLUMN IF NOT EXISTS last_prompt_est_tokens",
		"ADD COLUMN IF NOT EXISTS last_prompt_was_compacted",
		"ADD COLUMN IF NOT EXISTS tool_clear_marks",
		"chk_topic_segments_compaction_state",
		"CHECK (compaction_state IN ('normal', 'verify', 'suspended'))",
		"CREATE TABLE IF NOT EXISTS message_tool_steps",
		"CONSTRAINT uq_message_tool_steps_msg_step UNIQUE (assistant_message_id, step_index)",
		"idx_message_tool_steps_lookup",
		"idx_message_tool_steps_created_at",
		"ADD COLUMN IF NOT EXISTS api_format TEXT NOT NULL DEFAULT 'auto'",
		"chk_models_api_format",
		"CHECK (api_format IN ('auto', 'openai_chat', 'openai_responses'))",
		"n.nspname = current_schema()",
		"SET supports_caching = true",
		"WHERE supports_caching = false",
		"regexp_replace(lower(btrim(provider_model_id)), '^.*/', '')",
		"o3($|[-.])|o4($|[-.])",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0015_v27_context_kv_cache.sql missing expected fragment: %s", needle)
		}
	}

	// Verify the backfill regex matches o3/o4 with proper word boundaries and rejects o300/o4k.
	reExtract := regexp.MustCompile(`~ '([^']+)'`)
	m := reExtract.FindStringSubmatch(sql)
	if len(m) < 2 {
		t.Fatalf("could not extract backfill regex from 0015_v27_context_kv_cache.sql")
	}
	backfillRE := regexp.MustCompile(m[1])
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"o3", true},
		{"o3-mini", true},
		{"o3.1", true},
		{"o4", true},
		{"o4-mini", true},
		{"o300", false},
		{"o3_custom", false},
		{"o4k", false},
		{"claude-sonnet-4-20250514", true},
		{"gpt-5", true},
		{"deepseek-chat", true},
	} {
		if got := backfillRE.MatchString(tc.id); got != tc.want {
			t.Errorf("0015 backfill regex match(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestEmbeddedMigration0016V28MemoryV3(t *testing.T) {
	raw, err := Files.ReadFile("0016_v28_memory_v3.sql")
	if err != nil {
		t.Fatalf("read 0016_v28_memory_v3.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "CREATE EXTENSION") {
		t.Errorf("0016_v28_memory_v3.sql must not introduce any CREATE EXTENSION statements")
	}
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Errorf("0016_v28_memory_v3.sql must not use CONCURRENTLY inside migration transaction")
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0016_v28_memory_v3.sql must use current_schema(), not hardcoded 'public'")
	}

	required := []string{
		"ADD COLUMN IF NOT EXISTS memory_kind",
		"ADD COLUMN IF NOT EXISTS access_count",
		"ADD COLUMN IF NOT EXISTS last_accessed_at",
		"ADD COLUMN IF NOT EXISTS valid_from",
		"ADD COLUMN IF NOT EXISTS valid_until",
		"ADD COLUMN IF NOT EXISTS superseded_by",
		"REFERENCES memories(id) ON DELETE SET NULL",
		"ADD COLUMN IF NOT EXISTS fact_group_id",
		"ADD COLUMN IF NOT EXISTS search_tsv",
		"SET memory_kind = 'episodic'",
		"SET valid_from = created_at",
		"SET valid_until = COALESCE(expires_at, updated_at)",
		"SET fact_group_id = id",
		"n.nspname = current_schema()",
		"chk_memories_memory_kind",
		"CHECK (memory_kind IN ('profile', 'procedural', 'semantic', 'episodic'))",
		"chk_memories_access_count_nonneg",
		"CHECK (access_count >= 0)",
		"memories_archived_reason_check",
		"'completed', 'canceled', 'superseded'",
		"idx_memories_fact_group",
		"idx_memories_active_valid_kind",
		"WHERE status = 'active' AND valid_until IS NULL",
		"idx_memories_search_tsv",
		"USING GIN (search_tsv)",
		"WHERE search_tsv IS NOT NULL",
		"idx_memories_backfill_null_tsv",
		"ADD COLUMN IF NOT EXISTS procedural_snapshot",
		"idx_topic_segments_search_tsv",
		"idx_topic_segments_backfill_null_tsv",
		"idx_messages_search_tsv",
		"idx_messages_backfill_null_tsv",
		"memory_revisions_action_check",
		"'supersede', 'complete', 'cancel'",
		"usage_ledger_call_type_check",
		"'memory_rewrite'",
		"bg_jobs_kind_check",
		"'search_tokens_backfill'",
		"'memory_v3_policy'",
		"ON CONFLICT (key) DO NOTHING",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0016_v28_memory_v3.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0017V29IdleTopicRouting(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlCount := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlCount++
		}
	}
	if sqlCount < 17 {
		t.Fatalf("expected at least 17 embedded SQL migrations, got %d", sqlCount)
	}

	raw, err := Files.ReadFile("0017_v29_idle_topic_routing.sql")
	if err != nil {
		t.Fatalf("read 0017_v29_idle_topic_routing.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "CREATE EXTENSION") {
		t.Errorf("0017_v29_idle_topic_routing.sql must not introduce any CREATE EXTENSION statements")
	}
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Errorf("0017_v29_idle_topic_routing.sql must not use CONCURRENTLY inside migration transaction")
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0017_v29_idle_topic_routing.sql must use current_schema(), not hardcoded 'public'")
	}

	required := []string{
		"ADD COLUMN IF NOT EXISTS ended_at",
		"ADD COLUMN IF NOT EXISTS last_user_interaction_at",
		"ADD COLUMN IF NOT EXISTS preheated_summary",
		"ADD COLUMN IF NOT EXISTS preheated_through_seq",
		"ADD COLUMN IF NOT EXISTS preheated_at",
		"ADD COLUMN IF NOT EXISTS carryover_summary",
		"ADD COLUMN IF NOT EXISTS routing_meta",
		"SET ended_at = updated_at",
		"WHERE status = 'closed'",
		"AND ended_at IS NULL",
		"n.nspname = current_schema()",
		"chk_topic_segments_preheated_seq_nonneg",
		"CHECK (preheated_through_seq >= 0)",
		"usage_ledger_call_type_check",
		"'topic_routing'",
		"bg_jobs_kind_check",
		"'topic_preheat'",
		"'idle_topic_routing_policy'",
		`"idle_minutes": 30`,
		`"long_idle_hours": 24`,
		`"preheat_idle_minutes": 10`,
		`"carryover_max_tokens": 300`,
		"ON CONFLICT (key) DO NOTHING",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0017_v29_idle_topic_routing.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0018V210Attachments(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlCount := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlCount++
		}
	}
	if sqlCount < 18 {
		t.Fatalf("expected at least 18 embedded SQL migrations, got %d", sqlCount)
	}

	raw, err := Files.ReadFile("0018_v210_attachments.sql")
	if err != nil {
		t.Fatalf("read 0018_v210_attachments.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "CREATE EXTENSION") {
		t.Errorf("0018_v210_attachments.sql must not introduce any CREATE EXTENSION statements")
	}
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Errorf("0018_v210_attachments.sql must not use CONCURRENTLY inside migration transaction")
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0018_v210_attachments.sql must use current_schema(), not hardcoded 'public'")
	}

	required := []string{
		"ADD COLUMN IF NOT EXISTS is_encrypted BOOLEAN NOT NULL DEFAULT false",
		"ADD COLUMN IF NOT EXISTS exif_oriented BOOLEAN NOT NULL DEFAULT false",
		"ADD COLUMN IF NOT EXISTS text_encoding TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS storage_bucket TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE attachment_blob_gc",
		"n.nspname = current_schema()",
		"chk_attachments_text_encoding",
		"'utf-8', 'utf-16le', 'utf-16be', 'gb18030'",
		"chk_attachments_storage_driver_v210",
		"'local', 's3', 'memory'",
		"CREATE INDEX IF NOT EXISTS idx_attachment_blob_gc_driver_due",
		"ON attachment_blob_gc (storage_driver, delete_after)",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0018_v210_attachments.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0019V55DefaultFairyGraphite(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlCount := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlCount++
		}
	}
	if sqlCount < 19 {
		t.Fatalf("expected at least 19 embedded SQL migrations, got %d", sqlCount)
	}

	raw, err := Files.ReadFile("0019_v55_default_fairy_graphite.sql")
	if err != nil {
		t.Fatalf("read 0019_v55_default_fairy_graphite.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "CREATE EXTENSION") {
		t.Errorf("0019_v55_default_fairy_graphite.sql must not introduce any CREATE EXTENSION statements")
	}
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Errorf("0019_v55_default_fairy_graphite.sql must not use CONCURRENTLY inside migration transaction")
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0019_v55_default_fairy_graphite.sql must use current_schema(), not hardcoded 'public'")
	}

	required := []string{
		"ALTER TABLE bots",
		"ALTER COLUMN avatar_color SET DEFAULT 'graphite'",
		"ALTER TABLE oauth_connector_apps",
		"ALTER COLUMN color SET DEFAULT 'graphite'",
		"UPDATE bots",
		"SET avatar_color = 'graphite'",
		"WHERE is_default = TRUE",
		"AND deleted_at IS NULL",
		"AND avatar_color = 'emerald'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0019_v55_default_fairy_graphite.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0020V211SendMessageAdminPrompt(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlCount := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlCount++
		}
	}
	if sqlCount < 20 {
		t.Fatalf("expected at least 20 embedded SQL migrations, got %d", sqlCount)
	}

	raw, err := Files.ReadFile("0020_v211_sendmessage_admin_prompt.sql")
	if err != nil {
		t.Fatalf("read 0020_v211_sendmessage_admin_prompt.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "CREATE EXTENSION") {
		t.Errorf("0020_v211_sendmessage_admin_prompt.sql must not introduce any CREATE EXTENSION statements")
	}
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Errorf("0020_v211_sendmessage_admin_prompt.sql must not use CONCURRENTLY inside migration transaction")
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0020_v211_sendmessage_admin_prompt.sql must use current_schema(), not hardcoded 'public'")
	}

	required := []string{
		"ALTER TABLE messages",
		"ADD COLUMN IF NOT EXISTS run_id",
		"ADD COLUMN IF NOT EXISTS bubble_index",
		"ADD COLUMN IF NOT EXISTS is_carrier",
		"ADD COLUMN IF NOT EXISTS turn_outcome",
		"n.nspname = current_schema()",
		"chk_messages_bubble_index_nonneg",
		"CHECK (bubble_index >= 0)",
		"chk_messages_turn_outcome",
		"CHECK (turn_outcome IN ('', 'completed', 'stopped', 'failed'))",
		"CREATE INDEX IF NOT EXISTS idx_messages_bot_parent_user",
		"ON messages (user_id, bot_id, parent_user_message_id, seq ASC)",
		"CREATE INDEX IF NOT EXISTS idx_messages_bot_run",
		"ON messages (user_id, bot_id, run_id, seq ASC)",
		"ALTER TABLE topic_segments",
		"ADD COLUMN IF NOT EXISTS system_prompt_version",
		"ADD COLUMN IF NOT EXISTS system_prompt_snapshot",
		"ADD COLUMN IF NOT EXISTS system_prompt_hash",
		"chk_topic_segments_sysprompt_ver_nonneg",
		"CHECK (system_prompt_version >= 0)",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0020_v211_sendmessage_admin_prompt.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0021V214ContextPolishing(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0021_v214_context_polishing.sql")
	if err != nil {
		t.Fatalf("read 0021_v214_context_polishing.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "CREATE EXTENSION") {
		t.Errorf("0021_v214_context_polishing.sql must not introduce any CREATE EXTENSION statements")
	}
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Errorf("0021_v214_context_polishing.sql must not use CONCURRENTLY inside migration transaction")
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0021_v214_context_polishing.sql must use current_schema(), not hardcoded 'public'")
	}

	required := []string{
		"ADD COLUMN IF NOT EXISTS pending_compaction_summary",
		"ADD COLUMN IF NOT EXISTS pending_compacted_through_seq",
		"ADD COLUMN IF NOT EXISTS pending_compaction_created_at",
		"current_schema()::regnamespace",
		"chk_topic_segments_pending_compacted_seq_nonneg",
		"CHECK (pending_compacted_through_seq >= 0)",
		"bg_jobs_kind_check",
		"'memory_extract'",
		"'topic_compact'",
		"'memory_embed'",
		"'ttl_sweep'",
		"'attachment_gc'",
		"'approval_expire'",
		"'overflow_gc'",
		"'memory_sleep_sweep'",
		"'memory_sleep_user'",
		"'search_tokens_backfill'",
		"'topic_preheat'",
		"'context_precompact'",
		"memory_v3_policy",
		`"recall_light_gate_enabled": true`,
		"NOT (value_json ? 'recall_light_gate_enabled')",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0021_v214_context_polishing.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0022V215DecisionAPI(t *testing.T) {
	raw, err := Files.ReadFile("0022_v215_decision_api.sql")
	if err != nil {
		t.Fatalf("read 0022_v215_decision_api.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY", "CREATE TABLE", "ALTER TABLE"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0022_v215_decision_api.sql must not contain %q", forbidden)
		}
	}
	required := []string{
		"idle_topic_routing_policy",
		`"decision_related_threshold": 0.7`,
		"NOT (value_json ? 'decision_related_threshold')",
		"DELETE FROM system_settings",
		"key = 'decision_model_id'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0022_v215_decision_api.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0023V216SidebarInspectorRefinement(t *testing.T) {
	raw, err := Files.ReadFile("0023_v216_sidebar_inspector_refinement.sql")
	if err != nil {
		t.Fatalf("read 0023_v216_sidebar_inspector_refinement.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0023_v216_sidebar_inspector_refinement.sql must not contain %q", forbidden)
		}
	}
	if strings.Contains(sql, "nspname = 'public'") || strings.Contains(sql, "table_schema = 'public'") {
		t.Errorf("0023_v216_sidebar_inspector_refinement.sql must use current_schema(), not hardcoded 'public'")
	}
	required := []string{
		"ADD COLUMN IF NOT EXISTS system_event JSONB NULL",
		"current_schema()::regnamespace",
		"messages_role_check",
		"CHECK (role IN ('user', 'assistant', 'system_event'))",
		"ADD COLUMN IF NOT EXISTS bot_id UUID NULL REFERENCES bots(id) ON DELETE CASCADE",
		"mcp_servers_scope_check",
		"CHECK (scope IN ('global', 'user', 'bot'))",
		"chk_mcp_scope_owner",
		"idx_mcp_servers_bot_scope",
		"UPDATE bots",
		"SET allow_client_tools = true",
		"DELETE FROM bot_connector_overrides",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0023_v216_sidebar_inspector_refinement.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0024V2173DBotAvatars(t *testing.T) {
	raw, err := Files.ReadFile("0024_v217_3d_bot_avatars.sql")
	if err != nil {
		t.Fatalf("read 0024_v217_3d_bot_avatars.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY", "TABLE_SCHEMA = 'PUBLIC'", "NSPNAME = 'PUBLIC'", "UPDATE OAUTH_CONNECTOR_APPS", "ALTER TABLE OAUTH_CONNECTOR_APPS"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0024_v217_3d_bot_avatars.sql must not contain %q", forbidden)
		}
	}
	required := []string{
		"table_schema = current_schema()",
		"ALTER TABLE bots ALTER COLUMN avatar SET DEFAULT 'clover'",
		"WHEN 'blob'      THEN 'blob'",
		"WHEN 'clover'    THEN 'clover'",
		"WHEN 'gem'       THEN 'gem'",
		"WHEN 'spark'     THEN 'clover'",
		"WHEN 'sparkles'  THEN 'clover'",
		"WHEN 'terminal'  THEN 'square'",
		"WHEN 'feather'   THEN 'flower'",
		"WHEN 'book'      THEN 'teardrop'",
		"WHEN 'compass'   THEN 'sparkle'",
		"WHEN 'bolt'      THEN 'star'",
		"WHEN 'coffee'    THEN 'blob'",
		"WHEN 'bulb'      THEN 'cloud'",
		"WHEN 'globe'     THEN 'tablet'",
		"WHEN 'calendar'  THEN 'house'",
		"WHEN 'chart'     THEN 'hex'",
		"WHEN 'wallet'    THEN 'wedge'",
		"WHEN 'plane'     THEN 'cloud'",
		"WHEN 'heart'     THEN 'heart'",
		"WHEN 'music'     THEN 'star'",
		"WHEN 'briefcase' THEN 'gem'",
		"ELSE 'clover'",
		"WHERE avatar IS NULL",
		"OR avatar NOT IN (",
		"'blob', 'cloud', 'square', 'sparkle', 'clover', 'heart', 'flower'",
		"'teardrop', 'tablet', 'wedge', 'house', 'star', 'hex', 'gem'",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0024_v217_3d_bot_avatars.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0025V218ExaWebSearch(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0025_v218_exa_web_search.sql")
	if err != nil {
		t.Fatalf("read 0025_v218_exa_web_search.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY", "CREATE TABLE", "ALTER TABLE"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0025_v218_exa_web_search.sql must not contain %q", forbidden)
		}
	}
	required := []string{
		"INSERT INTO system_settings",
		"ON CONFLICT (key) DO NOTHING",
		"'web_search_config'",
		"'provider', 'exa'",
		"'search_type', 'auto'",
		"'content_mode', 'highlights'",
		"'num_results', 5",
		"'max_characters', 2000",
		"'max_age_hours', -1",
		"'timeout_seconds', 15",
		"COALESCE(lower(trim(value_json->>'provider')), '') <> 'exa'",
		"COALESCE(lower(trim(value_json->>'provider')), '') = 'exa'",
		"|| value_json",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0025_v218_exa_web_search.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0026V30MobileFoundation(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0026_v30_mobile_foundation.sql")
	if err != nil {
		t.Fatalf("read 0026_v30_mobile_foundation.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY", "TABLE_SCHEMA = 'PUBLIC'", "NSPNAME = 'PUBLIC'"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0026_v30_mobile_foundation.sql must not contain %q", forbidden)
		}
	}
	required := []string{
		"CREATE TABLE IF NOT EXISTS user_push_tokens",
		"REFERENCES users(id) ON DELETE CASCADE",
		"REFERENCES user_sessions(id) ON DELETE CASCADE",
		"CHECK (platform IN ('ios', 'android'))",
		"CHECK (environment IN ('sandbox', 'production'))",
		"CHECK (quiet_start_hour BETWEEN 0 AND 23)",
		"CHECK (quiet_end_hour BETWEEN 0 AND 23)",
		"CONSTRAINT uq_user_push_tokens_platform_token UNIQUE (platform, push_token)",
		"CREATE INDEX IF NOT EXISTS idx_user_push_tokens_user_id",
		"CREATE INDEX IF NOT EXISTS idx_user_push_tokens_session_id",
		"ALTER TABLE oauth_states",
		"ADD COLUMN IF NOT EXISTS client_platform TEXT NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS mobile_redirect_uri TEXT NOT NULL DEFAULT ''",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0026_v30_mobile_foundation.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0027V30TopicRoutingThreshold(t *testing.T) {
	raw, err := Files.ReadFile("0027_v30_topic_routing_threshold.sql")
	if err != nil {
		t.Fatalf("read 0027_v30_topic_routing_threshold.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY", "CREATE TABLE", "ALTER TABLE"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0027_v30_topic_routing_threshold.sql must not contain %q", forbidden)
		}
	}
	for _, needle := range []string{
		"idle_topic_routing_policy",
		"decision_related_threshold",
		"jsonb_set",
		"= '0.5'",
		"'0.7'::jsonb",
	} {
		if !strings.Contains(sql, needle) {
			t.Errorf("0027_v30_topic_routing_threshold.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0028V220OAuthConnectorIcons(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0028_v220_oauth_connector_icons.sql")
	if err != nil {
		t.Fatalf("read 0028_v220_oauth_connector_icons.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY", "DROP COLUMN", "DROP TABLE"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0028_v220_oauth_connector_icons.sql must not contain %q", forbidden)
		}
	}
	required := []string{
		"ALTER TABLE oauth_connector_apps",
		"ADD COLUMN IF NOT EXISTS icon_updated_at TIMESTAMPTZ NULL",
		"CREATE TABLE IF NOT EXISTS oauth_connector_app_icons",
		"REFERENCES oauth_connector_apps(id) ON DELETE CASCADE",
		"'image/png'",
		"'image/jpeg'",
		"'image/webp'",
		"2097152",
		"etag",
		"updated_at",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0028_v220_oauth_connector_icons.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0029V32PushTokenLocale(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0029_v32_push_token_locale.sql")
	if err != nil {
		t.Fatalf("read 0029_v32_push_token_locale.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{"CREATE EXTENSION", "CONCURRENTLY", "DROP COLUMN", "DROP TABLE", "TABLE_SCHEMA = 'PUBLIC'", "NSPNAME = 'PUBLIC'"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0029_v32_push_token_locale.sql must not contain %q", forbidden)
		}
	}
	required := []string{
		"ALTER TABLE user_push_tokens",
		"ADD COLUMN IF NOT EXISTS locale TEXT NOT NULL DEFAULT ''",
	}
	for _, needle := range required {
		if !strings.Contains(sql, needle) {
			t.Errorf("0029_v32_push_token_locale.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0030V43EmailAccountsAndAutomations(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0030_v43_email_accounts_and_automations.sql")
	if err != nil {
		t.Fatalf("read 0030_v43_email_accounts_and_automations.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{
		"CREATE EXTENSION",
		"CONCURRENTLY",
		"DROP COLUMN",
		"DROP TABLE",
		"TABLE_SCHEMA = 'PUBLIC'",
		"NSPNAME = 'PUBLIC'",
		"LOCKED_UNTIL <= NOW()",
	} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0030_v43_email_accounts_and_automations.sql must not contain %q", forbidden)
		}
	}
	normalized := strings.Join(strings.Fields(sql), " ")
	required := []string{
		"CREATE TABLE IF NOT EXISTS user_email_accounts",
		"uq_user_email_accounts_user_addr",
		"idx_user_email_accounts_single_default",
		"imap_port <> 25",
		"smtp_port <> 25",
		"CREATE TABLE IF NOT EXISTS email_folder_cursors",
		"ON email_folder_cursors (next_poll_at ASC, locked_until)",
		"CREATE TABLE IF NOT EXISTS email_automations",
		"unread_spend_guard",
		"CREATE TABLE IF NOT EXISTS email_automation_runs",
		"uq_email_automation_runs_dedupe",
		"CREATE TABLE IF NOT EXISTS email_send_receipts",
		"sync_events_entity_type_check",
		"'email_automation'",
		"usage_ledger_call_type_check",
		"'email_gate'",
		"'email_trigger'",
		"current_schema()::regnamespace",
		"'email_policy'",
		"ON CONFLICT (key) DO NOTHING",
		"send_enabled BOOLEAN NOT NULL DEFAULT TRUE",
		"smtp_username TEXT NOT NULL DEFAULT ''",
		"smtp_password_enc TEXT NOT NULL DEFAULT ''",
		"'unknown'",
		"'gmail'", "'icloud'", "'outlook'", "'qq'", "'qq_exmail'", "'netease_163'", "'netease_126'",
		"'netease_yeah'", "'netease_qiye'", "'aliyun'", "'feishu'", "'sina'", "'fastmail'", "'custom'",
	}
	for _, needle := range required {
		if !strings.Contains(normalized, needle) {
			t.Errorf("0030_v43_email_accounts_and_automations.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0031V44BrowserHandoffs(t *testing.T) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatalf("read embedded migrations dir: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0031_v44_browser_handoffs.sql")
	if err != nil {
		t.Fatalf("read 0031_v44_browser_handoffs.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{
		"CREATE EXTENSION",
		"CONCURRENTLY",
		"DROP COLUMN",
		"DROP TABLE",
		"TABLE_SCHEMA = 'PUBLIC'",
		"NSPNAME = 'PUBLIC'",
		"EXPIRES_AT <= NOW()",
		"EXPIRES_AT > NOW()",
	} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0031_v44_browser_handoffs.sql must not contain %q", forbidden)
		}
	}
	normalized := strings.Join(strings.Fields(sql), " ")
	required := []string{
		"CREATE TABLE IF NOT EXISTS browser_handoffs",
		"id UUID PRIMARY KEY DEFAULT gen_random_uuid()",
		"user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE",
		"bot_id UUID NOT NULL REFERENCES bots(id) ON DELETE CASCADE",
		"message_id UUID NOT NULL REFERENCES messages(id) ON DELETE CASCADE",
		"CHECK (kind IN ('login', 'captcha', 'payment', 'confirm', 'other'))",
		"CHECK (status IN ('waiting_human', 'resumed', 'cancelled', 'expired'))",
		"idx_browser_handoffs_bot_waiting",
		"idx_browser_handoffs_message",
		"idx_browser_handoffs_pending_expire",
		"WHERE status = 'waiting_human'",
		"messages_status_check",
		"'awaiting_browser_human'",
		"sync_events_entity_type_check",
		"'email_automation', 'browser_handoff'",
		"current_schema()::regnamespace",
	}
	for _, needle := range required {
		if !strings.Contains(normalized, needle) {
			t.Errorf("0031_v44_browser_handoffs.sql missing expected fragment: %s", needle)
		}
	}
}

func TestEmbeddedMigration0032V45Skills(t *testing.T) {
	entries, err := Files.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir embedded migrations: %v", err)
	}
	sqlFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	if len(sqlFiles) != 32 {
		t.Fatalf("expected exactly 32 continuous embedded SQL migrations (0001..0032), got %d: %v", len(sqlFiles), sqlFiles)
	}

	raw, err := Files.ReadFile("0032_v45_skills.sql")
	if err != nil {
		t.Fatalf("read 0032_v45_skills.sql: %v", err)
	}
	sql := string(raw)
	upper := strings.ToUpper(sql)
	for _, forbidden := range []string{
		"CREATE EXTENSION",
		"CONCURRENTLY",
		"DROP COLUMN",
		"DROP TABLE",
		"TABLE_SCHEMA = 'PUBLIC'",
		"NSPNAME = 'PUBLIC'",
		"BOT_SKILL_OVERRIDES",
		"DEFAULT_ENABLED",
		"SKILL_CHANGED",
		"ALTER TABLE MESSAGES",
	} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("0032_v45_skills.sql must not contain %q", forbidden)
		}
	}
	normalized := strings.Join(strings.Fields(sql), " ")
	required := []string{
		"CREATE TABLE IF NOT EXISTS skills",
		"CREATE TABLE IF NOT EXISTS skill_assets",
		"CHECK (scope IN ('global', 'bot'))",
		"owner_user_id UUID NULL REFERENCES users(id) ON DELETE CASCADE",
		"bot_id UUID NULL REFERENCES bots(id) ON DELETE CASCADE",
		"CONSTRAINT chk_skills_scope_owner CHECK",
		"uq_skills_global_slug",
		"uq_skills_bot_slug",
		"idx_skills_global_enabled_order",
		"idx_skills_bot_owner_order",
		"skill_id UUID NOT NULL REFERENCES skills(id) ON DELETE CASCADE",
		"CHECK (size_bytes > 0 AND size_bytes <= 5242880)",
		"CHECK (octet_length(data) = size_bytes)",
		"uq_skill_assets_skill_path",
		"sync_events_entity_type_check",
		"'email_automation', 'browser_handoff', 'skill'",
		"current_schema()::regnamespace",
	}
	for _, needle := range required {
		if !strings.Contains(normalized, needle) {
			t.Errorf("0032_v45_skills.sql missing expected fragment: %s", needle)
		}
	}
}




