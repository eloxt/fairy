package migrations

import (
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
