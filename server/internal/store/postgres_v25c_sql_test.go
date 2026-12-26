package store

import (
	"os"
	"strings"
	"testing"
)

func TestPostgresV25C_StartupRecoverySQLInvariants(t *testing.T) {
	raw, err := os.ReadFile("postgres_v25c.go")
	if err != nil {
		t.Fatalf("read postgres_v25c.go: %v", err)
	}
	src := string(raw)

	extractFunc := func(sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found in postgres_v25c.go", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\nfunc (s *PostgresStore)")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end]
	}

	// Advisory lock uses dedicated pool connection with session-level pg_try_advisory_lock / pg_advisory_unlock.
	lockBody := extractFunc("func (s *PostgresStore) TryAcquireStartupRecoveryLock(")
	for _, want := range []string{"s.pool.Acquire", "pg_try_advisory_lock", "pg_advisory_unlock"} {
		if !strings.Contains(lockBody, want) {
			t.Fatalf("TryAcquireStartupRecoveryLock missing %q:\n%s", want, lockBody)
		}
	}

	// Step 1 approvals: bounded by updated_at >= $1 AND updated_at <= $2, deterministic ORDER BY id ASC, SKIP LOCKED.
	appBody := extractFunc("func (s *PostgresStore) FailStaleExecutingToolApprovalsSince(")
	for _, want := range []string{"status = 'executing'", "updated_at >= $1", "updated_at <= $2", "ORDER BY id ASC", "FOR UPDATE SKIP LOCKED"} {
		if !strings.Contains(appBody, want) {
			t.Fatalf("FailStaleExecutingToolApprovalsSince missing %q:\n%s", want, appBody)
		}
	}

	// Step 1 streaming messages: strictly bounded to updated_at >= $1 AND updated_at <= $2.
	msgBody := extractFunc("func (s *PostgresStore) ListStaleStreamingMessages(")
	for _, want := range []string{"status = 'streaming'", "updated_at >= $1", "updated_at <= $2", "ORDER BY updated_at ASC, id ASC"} {
		if !strings.Contains(msgBody, want) {
			t.Fatalf("ListStaleStreamingMessages missing %q:\n%s", want, msgBody)
		}
	}

	// Step 2 active runs: strictly bounded to deleted_at IS NULL AND updated_at >= $1 AND updated_at <= $2.
	botBody := extractFunc("func (s *PostgresStore) ListBotsWithActiveRunSince(")
	for _, want := range []string{"active_run_id IS NOT NULL", "deleted_at IS NULL", "updated_at >= $1", "updated_at <= $2"} {
		if !strings.Contains(botBody, want) {
			t.Fatalf("ListBotsWithActiveRunSince missing %q:\n%s", want, botBody)
		}
	}

	// Conditional mutations guard against concurrent completion/replacement races.
	delBody := extractFunc("func (s *PostgresStore) DeleteStreamingMessageIfEmpty(")
	for _, want := range []string{"DELETE FROM messages", "status = 'streaming'", "btrim(content) = ''"} {
		if !strings.Contains(delBody, want) {
			t.Fatalf("DeleteStreamingMessageIfEmpty missing %q:\n%s", want, delBody)
		}
	}
	failBody := extractFunc("func (s *PostgresStore) FailStreamingMessageIfStreaming(")
	for _, want := range []string{"SET status = 'failed'", "status = 'streaming'"} {
		if !strings.Contains(failBody, want) {
			t.Fatalf("FailStreamingMessageIfStreaming missing %q:\n%s", want, failBody)
		}
	}
	clearBody := extractFunc("func (s *PostgresStore) ClearBotActiveRunIfMatch(")
	for _, want := range []string{"SET active_run_id = NULL", "deleted_at IS NULL", "active_run_id = $3"} {
		if !strings.Contains(clearBody, want) {
			t.Fatalf("ClearBotActiveRunIfMatch missing %q:\n%s", want, clearBody)
		}
	}
}
