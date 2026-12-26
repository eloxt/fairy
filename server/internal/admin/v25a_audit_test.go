package admin

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
)

func TestAdminUpdateSystemSettingsV25_EmitsAuditLog(t *testing.T) {
	// B-P2-5: Updating memory_sleep_policy via UpdateSystemSettingsV25 must emit a structured slog audit log.
	svc, _ := newTestAdminService(t, "")

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prev)

	pol := store.DefaultMemorySleepPolicy()
	pol.Enabled = false
	pol.DailyTime = "04:15"
	if _, err := svc.UpdateSystemSettingsV25(context.Background(), UpdateSystemSettingsRequestV25{
		MemorySleep: &pol,
	}); err != nil {
		t.Fatalf("UpdateSystemSettingsV25: %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, "admin updated memory_sleep_policy") ||
		!strings.Contains(logged, "enabled=false") ||
		!strings.Contains(logged, "daily_time=04:15") {
		t.Fatalf("expected structured slog audit entry for memory_sleep_policy, got: %q", logged)
	}
}
