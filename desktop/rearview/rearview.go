// Package rearview implements Fairy's privacy-first local diagnostic footprint ledger.
// It uses a strictly closed 12-waypoint vocabulary (fail-closed), monotonic outcome degradation
// (✓ -> ? -> !), minute-level UTC timestamps, daily rolling JSONL files (7-day retention,
// 5,000 lines/day cap), and explicit user-triggered plain-text export.
// By design, this package contains zero network imports and zero automatic upload paths.
package rearview

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Waypoint is a closed-vocabulary diagnostic node identifier.
type Waypoint string

const (
	WaypointTurn       Waypoint = "turn"
	WaypointQuickChat  Waypoint = "quickchat"
	WaypointSSE        Waypoint = "sse"
	WaypointWS         Waypoint = "ws"
	WaypointLedger     Waypoint = "ledger"
	WaypointClientTool Waypoint = "client_tool"
	WaypointMCP        Waypoint = "mcp"
	WaypointProvider   Waypoint = "provider"
	WaypointSchedule   Waypoint = "schedule"
	WaypointUpdater    Waypoint = "updater"
	WaypointNotify     Waypoint = "notify"
	WaypointAuth       Waypoint = "auth"
)

var allowedWaypoints = map[Waypoint]bool{
	WaypointTurn:       true,
	WaypointQuickChat:  true,
	WaypointSSE:        true,
	WaypointWS:         true,
	WaypointLedger:     true,
	WaypointClientTool: true,
	WaypointMCP:        true,
	WaypointProvider:   true,
	WaypointSchedule:   true,
	WaypointUpdater:    true,
	WaypointNotify:     true,
	WaypointAuth:       true,
}

// IsValidWaypoint reports whether w belongs to the closed 12-waypoint vocabulary.
func IsValidWaypoint(w Waypoint) bool {
	return allowedWaypoints[w]
}

// Outcome represents an honest diagnostic receipt that only degrades monotonically: ✓ -> ? -> !.
type Outcome string

const (
	OutcomeOK      Outcome = "✓"
	OutcomeUnknown Outcome = "?"
	OutcomeError   Outcome = "!"
)

func outcomeRank(o Outcome) int {
	switch o {
	case OutcomeOK:
		return 0
	case OutcomeUnknown:
		return 1
	case OutcomeError:
		return 2
	default:
		return 1
	}
}

// DegradeOutcome returns the strictly worse outcome in the monotonic order ✓ -> ? -> !.
func DegradeOutcome(current, next Outcome) Outcome {
	if current == "" {
		if next == OutcomeOK || next == OutcomeUnknown || next == OutcomeError {
			return next
		}
		return OutcomeUnknown
	}
	if outcomeRank(next) > outcomeRank(current) {
		return next
	}
	return current
}

const (
	MaxDailyLines = 5000
	RetentionDays = 7
	OpenChainTTL  = 60 * time.Minute
)

// Hop records a single closed-vocabulary waypoint and its monotonically degraded outcome.
type Hop struct {
	Waypoint Waypoint `json:"w"`
	Outcome  Outcome  `json:"o"`
}

// Entry is one persisted JSONL record in YYYY-MM-DD.jsonl.
// Strictly contains minute-level UTC timestamp, opaque chain ID, closed-vocabulary hops, and final outcome.
type Entry struct {
	Minute  string  `json:"m"`
	ChainID string  `json:"id"`
	Hops    []Hop   `json:"h"`
	Outcome Outcome `json:"o"`
}

type openChain struct {
	id        string
	startedAt time.Time
	hops      []Hop
	hopIdx    map[Waypoint]int
	outcome   Outcome
}

// Ledger manages in-memory open diagnostic chains and daily rolling JSONL files on disk.
type Ledger struct {
	mu           sync.Mutex
	dir          string
	nowFn        func() time.Time
	open         map[string]*openChain
	dailyDate    string
	dailyLines   int
	lastPruneDay string
}

// NewLedger creates a local Rearview ledger writing under dir (e.g. <PathUserData>/rearview).
// If dir is empty, records stay in memory-free no-op mode until a valid dir is provided.
func NewLedger(dir string) *Ledger {
	return &Ledger{
		dir:   strings.TrimSpace(dir),
		nowFn: func() time.Time { return time.Now().UTC() },
		open:  make(map[string]*openChain),
	}
}

// SetNowFunc overrides the clock for deterministic tests.
func (l *Ledger) SetNowFunc(fn func() time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if fn == nil {
		l.nowFn = func() time.Time { return time.Now().UTC() }
	} else {
		l.nowFn = fn
	}
	l.mu.Unlock()
}

func (l *Ledger) now() time.Time {
	if l.nowFn != nil {
		return l.nowFn().UTC()
	}
	return time.Now().UTC()
}

func newChainID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("rv_%08x", uint32(time.Now().UnixNano()))
	}
	return "rv_" + hex.EncodeToString(b[:])
}

// StartChain opens a new diagnostic chain starting at first with initial honest outcome "?".
// Unregistered waypoints are silently dropped (fail-closed) and return "".
func (l *Ledger) StartChain(first Waypoint) string {
	if l == nil || !IsValidWaypoint(first) {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.flushExpiredLocked(now)

	id := newChainID()
	ch := &openChain{
		id:        id,
		startedAt: now,
		hops:      []Hop{{Waypoint: first, Outcome: OutcomeOK}},
		hopIdx:    map[Waypoint]int{first: 0},
		outcome:   OutcomeUnknown,
	}
	l.open[id] = ch
	return id
}

// Record adds or updates a waypoint in chainID. Unregistered waypoints are silently dropped.
// A waypoint's outcome can only degrade monotonically (✓ -> ? -> !).
func (l *Ledger) Record(chainID string, wp Waypoint, outcome Outcome) {
	if l == nil || chainID == "" || !IsValidWaypoint(wp) {
		return
	}
	if outcome != OutcomeOK && outcome != OutcomeUnknown && outcome != OutcomeError {
		outcome = OutcomeUnknown
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	ch, ok := l.open[chainID]
	if !ok {
		return
	}
	if idx, exists := ch.hopIdx[wp]; exists {
		ch.hops[idx].Outcome = DegradeOutcome(ch.hops[idx].Outcome, outcome)
	} else {
		ch.hopIdx[wp] = len(ch.hops)
		ch.hops = append(ch.hops, Hop{Waypoint: wp, Outcome: outcome})
	}
	if outcome == OutcomeError {
		ch.outcome = OutcomeError
	}
}

// FinishChain closes chainID with the given receipt outcome and persists it to the daily JSONL file.
// If any waypoint previously degraded to "!", the chain outcome stays "!" (monotonic error retention).
func (l *Ledger) FinishChain(chainID string, outcome Outcome) {
	if l == nil || chainID == "" {
		return
	}
	if outcome != OutcomeOK && outcome != OutcomeUnknown && outcome != OutcomeError {
		outcome = OutcomeUnknown
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	ch, ok := l.open[chainID]
	if !ok {
		return
	}
	delete(l.open, chainID)

	finalOutcome := outcome
	// Chain receipt starts at "?": an explicit "✓" completion receipt can promote from "?" to "✓"
	// unless the chain or any hop already recorded "!".
	if ch.outcome == OutcomeError {
		finalOutcome = OutcomeError
	} else {
		for _, h := range ch.hops {
			if h.Outcome == OutcomeError {
				finalOutcome = OutcomeError
				break
			}
		}
	}
	l.writeEntryLocked(Entry{
		Minute:  ch.startedAt.UTC().Format("2006-01-02T15:04Z"),
		ChainID: ch.id,
		Hops:    append([]Hop(nil), ch.hops...),
		Outcome: finalOutcome,
	}, ch.startedAt.UTC())
}

// RecordStandalone writes a single-waypoint footprint immediately (e.g. updater!, ledger!).
// Unregistered waypoints are silently dropped (fail-closed).
func (l *Ledger) RecordStandalone(wp Waypoint, outcome Outcome) {
	if l == nil || !IsValidWaypoint(wp) {
		return
	}
	if outcome != OutcomeOK && outcome != OutcomeUnknown && outcome != OutcomeError {
		outcome = OutcomeUnknown
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.flushExpiredLocked(now)
	l.writeEntryLocked(Entry{
		Minute:  now.Format("2006-01-02T15:04Z"),
		ChainID: newChainID(),
		Hops:    []Hop{{Waypoint: wp, Outcome: outcome}},
		Outcome: outcome,
	}, now)
}

// FlushExpired closes any open chain older than 60 minutes with honest outcome "?".
func (l *Ledger) FlushExpired(now time.Time) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.IsZero() {
		now = l.now()
	}
	return l.flushExpiredLocked(now.UTC())
}

func (l *Ledger) flushExpiredLocked(now time.Time) int {
	flushed := 0
	cutoff := now.Add(-OpenChainTTL)
	var expiredIDs []string
	for id, ch := range l.open {
		if !ch.startedAt.After(cutoff) {
			expiredIDs = append(expiredIDs, id)
		}
	}
	sort.Strings(expiredIDs)
	for _, id := range expiredIDs {
		ch := l.open[id]
		delete(l.open, id)
		finalOut := OutcomeUnknown
		if ch.outcome == OutcomeError {
			finalOut = OutcomeError
		}
		l.writeEntryLocked(Entry{
			Minute:  ch.startedAt.UTC().Format("2006-01-02T15:04Z"),
			ChainID: ch.id,
			Hops:    append([]Hop(nil), ch.hops...),
			Outcome: finalOut,
		}, ch.startedAt.UTC())
		flushed++
	}
	return flushed
}

func (l *Ledger) writeEntryLocked(e Entry, ts time.Time) {
	if l.dir == "" {
		return
	}
	day := ts.UTC().Format("2006-01-02")
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return
	}
	if l.lastPruneDay != day {
		l.pruneOldFilesLocked(ts.UTC())
		l.lastPruneDay = day
	}
	path := filepath.Join(l.dir, day+".jsonl")
	if l.dailyDate != day {
		l.dailyDate = day
		l.dailyLines = countFileLines(path)
	}
	if l.dailyLines >= MaxDailyLines {
		return
	}
	// Sanitize hops fail-closed before marshaling.
	validHops := make([]Hop, 0, len(e.Hops))
	for _, h := range e.Hops {
		if !IsValidWaypoint(h.Waypoint) {
			continue
		}
		o := h.Outcome
		if o != OutcomeOK && o != OutcomeUnknown && o != OutcomeError {
			o = OutcomeUnknown
		}
		validHops = append(validHops, Hop{Waypoint: h.Waypoint, Outcome: o})
	}
	if len(validHops) == 0 {
		return
	}
	e.Hops = validHops
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
	l.dailyLines++
}

func (l *Ledger) pruneOldFilesLocked(now time.Time) {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	cutoffDay := now.UTC().AddDate(0, 0, -RetentionDays).Format("2006-01-02")
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		day := strings.TrimSuffix(de.Name(), ".jsonl")
		if _, err := time.Parse("2006-01-02", day); err != nil {
			continue
		}
		if day < cutoffDay {
			_ = os.Remove(filepath.Join(l.dir, de.Name()))
		}
	}
}

func countFileLines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "" {
			n++
		}
	}
	return n
}

// FormatEntry formats one Entry into the strict 4-column plain-text diagnostic line:
//   2026-12-26T07:40Z  rv_a1b2c3d4  turn>sse>provider ✓
func FormatEntry(e Entry) (string, bool) {
	if len(e.Hops) == 0 {
		return "", false
	}
	// Validate minute timestamp strictly.
	if _, err := time.Parse("2006-01-02T15:04Z", e.Minute); err != nil {
		return "", false
	}
	if !strings.HasPrefix(e.ChainID, "rv_") || len(e.ChainID) > 20 {
		return "", false
	}
	parts := make([]string, 0, len(e.Hops))
	for _, h := range e.Hops {
		if !IsValidWaypoint(h.Waypoint) {
			return "", false
		}
		token := string(h.Waypoint)
		if h.Outcome == OutcomeError {
			token += "!"
		} else if h.Outcome == OutcomeUnknown {
			token += "?"
		}
		parts = append(parts, token)
	}
	out := e.Outcome
	if out != OutcomeOK && out != OutcomeUnknown && out != OutcomeError {
		out = OutcomeUnknown
	}
	return fmt.Sprintf("%s  %s  %s %s", e.Minute, e.ChainID, strings.Join(parts, ">"), out), true
}

// ExportText writes all retained local footprints (oldest day first) as strict 4-column plain text.
func (l *Ledger) ExportText(w io.Writer) error {
	if l == nil || w == nil {
		return nil
	}
	l.mu.Lock()
	now := l.now()
	l.flushExpiredLocked(now)
	dir := l.dir
	l.mu.Unlock()

	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var files []string
	for _, de := range entries {
		if !de.IsDir() && strings.HasSuffix(de.Name(), ".jsonl") {
			files = append(files, de.Name())
		}
	}
	sort.Strings(files)

	for _, name := range files {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 8192), 64*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var e Entry
			if json.Unmarshal([]byte(line), &e) != nil {
				continue
			}
			formatted, ok := FormatEntry(e)
			if !ok {
				continue
			}
			if _, err := io.WriteString(w, formatted+"\n"); err != nil {
				_ = f.Close()
				return err
			}
		}
		_ = f.Close()
	}
	return nil
}

// ExportToFile writes the sanitized plain-text diagnostic footprints atomically to destPath.
func (l *Ledger) ExportToFile(destPath string) error {
	destPath = strings.TrimSpace(destPath)
	if destPath == "" {
		return fmt.Errorf("empty export path")
	}
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".fairy-diag-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := l.ExportText(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
