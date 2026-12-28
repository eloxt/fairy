package rearview

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRearviewClosedVocabularyAndMonotonicOutcomes(t *testing.T) {
	dir := t.TempDir()
	baseTime := time.Date(2026, 12, 26, 7, 40, 29, 0, time.UTC)
	l := NewLedger(dir)
	l.SetNowFunc(func() time.Time { return baseTime })

	// Unregistered waypoint must be dropped fail-closed.
	if cid := l.StartChain(Waypoint("secret_prompt_text")); cid != "" {
		t.Fatalf("expected unregistered waypoint to be rejected, got %q", cid)
	}
	l.RecordStandalone(Waypoint("/Users/alice/secret"), OutcomeError)

	// Valid chain with monotonic degradation: ✓ -> ? -> ! (cannot upgrade back to ✓).
	cid := l.StartChain(WaypointTurn)
	if cid == "" {
		t.Fatal("expected valid chain ID")
	}
	l.Record(cid, Waypoint("unknown_hop"), OutcomeError) // dropped silently
	l.Record(cid, WaypointSSE, OutcomeOK)
	l.Record(cid, WaypointSSE, OutcomeUnknown)
	l.Record(cid, WaypointSSE, OutcomeOK) // must stay "?"
	l.Record(cid, WaypointProvider, OutcomeError)
	l.Record(cid, WaypointProvider, OutcomeOK) // must stay "!"
	l.FinishChain(cid, OutcomeOK)              // any hop "!" keeps chain outcome "!"

	var buf bytes.Buffer
	if err := l.ExportText(&buf); err != nil {
		t.Fatalf("ExportText: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d:\n%s", len(lines), buf.String())
	}
	line := lines[0]
	// Minute-level UTC timestamp, 4-column plain text, monotonic hop receipts.
	wantRe := regexp.MustCompile(`^2026-12-26T07:40Z  rv_[0-9a-f]{8}  turn>sse\?>provider! !$`)
	if !wantRe.MatchString(line) {
		t.Fatalf("exported line mismatch:\ngot:  %q\nwant: %s", line, wantRe.String())
	}
}

func TestRearviewOpenChainExpiresToUnknown(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	l := NewLedger(dir)
	l.SetNowFunc(func() time.Time { return now })

	cid := l.StartChain(WaypointQuickChat)
	l.Record(cid, WaypointTurn, OutcomeOK)

	// Advance clock by 61 minutes -> open chain flushes honestly as "?".
	flushed := l.FlushExpired(now.Add(61 * time.Minute))
	if flushed != 1 {
		t.Fatalf("expected 1 flushed open chain, got %d", flushed)
	}

	var buf bytes.Buffer
	if err := l.ExportText(&buf); err != nil {
		t.Fatalf("ExportText: %v", err)
	}
	out := strings.TrimSpace(buf.String())
	if !strings.HasSuffix(out, "quickchat>turn ?") {
		t.Fatalf("expected expired open chain to end with 'quickchat>turn ?', got %q", out)
	}
}

func TestRearviewRetentionAndDailyCap(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	// Seed an old file (10 days ago) and a retained file (3 days ago).
	oldFile := filepath.Join(dir, "2026-12-16.jsonl")
	recentFile := filepath.Join(dir, "2026-12-23.jsonl")
	_ = os.WriteFile(oldFile, []byte(`{"m":"2026-12-16T10:00Z","id":"rv_00000001","h":[{"w":"auth","o":"✓"}],"o":"✓"}`+"\n"), 0o600)
	_ = os.WriteFile(recentFile, []byte(`{"m":"2026-12-23T10:00Z","id":"rv_00000002","h":[{"w":"auth","o":"✓"}],"o":"✓"}`+"\n"), 0o600)

	l := NewLedger(dir)
	l.SetNowFunc(func() time.Time { return now })

	l.RecordStandalone(WaypointUpdater, OutcomeOK)
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected 10-day-old file to be pruned, stat err=%v", err)
	}
	if _, err := os.Stat(recentFile); err != nil {
		t.Fatalf("expected 3-day-old file to be retained, err=%v", err)
	}

	// Verify daily cap stops at MaxDailyLines.
	l.mu.Lock()
	l.dailyLines = MaxDailyLines
	l.mu.Unlock()
	l.RecordStandalone(WaypointLedger, OutcomeError)

	todayRaw, err := os.ReadFile(filepath.Join(dir, "2026-12-26.jsonl"))
	if err != nil {
		t.Fatalf("read today jsonl: %v", err)
	}
	todayLines := strings.Split(strings.TrimSpace(string(todayRaw)), "\n")
	if len(todayLines) != 1 {
		t.Fatalf("expected cap to prevent write beyond MaxDailyLines, got %d lines", len(todayLines))
	}

	// Verify ExportToFile creates a clean 4-column plain text file.
	exportPath := filepath.Join(t.TempDir(), "fairy-diagnostics.txt")
	if err := l.ExportToFile(exportPath); err != nil {
		t.Fatalf("ExportToFile: %v", err)
	}
	exported, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatalf("read exported file: %v", err)
	}
	if strings.Contains(string(exported), "/Users/") || strings.Contains(string(exported), "Bearer") {
		t.Fatalf("exported diagnostics leaked sensitive data:\n%s", string(exported))
	}
}

func TestRearviewZeroNetworkImports(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "rearview.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse rearview.go: %v", err)
	}
	for _, imp := range f.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		if p == "net" || strings.HasPrefix(p, "net/") {
			t.Fatalf("rearview.go must have zero network imports, found %q", p)
		}
	}
}
