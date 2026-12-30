package clienttools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/filesecurity"
	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/shellrisk"
)

const (
	defaultShellTimeoutSeconds = 60
	maxShellTimeoutSeconds     = 300
	shellRingBufferCapBytes    = 2 << 20 // 2 MiB
	maxConcurrentBgShells      = 4
	shellSessionRetention      = 10 * time.Minute
	shellProgressInterval        = 250 * time.Millisecond
	shellSilentHeartbeatInterval = 1 * time.Second
	shellScratchRetention        = 7 * 24 * time.Hour
	shellProgressTailMaxBytes    = 4096
	shellOutputPreviewMaxRunes = 8000
	defaultShellOutputLimit    = 30000
	maxShellOutputLimit        = 65536
)

type shellExecInput struct {
	Command        string `json:"command"`
	CWD            string `json:"cwd,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	Background     bool   `json:"background,omitempty"`
	Shell          string `json:"shell,omitempty"`
}

type shellOutputInput struct {
	SessionID  string `json:"session_id"`
	Cursor     int64  `json:"cursor,omitempty"`
	LimitBytes int    `json:"limit_bytes,omitempty"`
}

type shellKillInput struct {
	SessionID string `json:"session_id"`
}

// shellRingBuffer stores up to capBytes of merged stdout+stderr while tracking absolute
// stream byte offsets for incremental cursor-based shell_output reads.
type shellRingBuffer struct {
	mu           sync.Mutex
	capBytes     int
	buf          []byte
	totalWritten int64
}

func newShellRingBuffer(capBytes int) *shellRingBuffer {
	if capBytes <= 0 {
		capBytes = shellRingBufferCapBytes
	}
	return &shellRingBuffer{
		capBytes: capBytes,
		buf:      make([]byte, 0, 4096),
	}
}

func (r *shellRingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.totalWritten += int64(len(p))
	if len(p) >= r.capBytes {
		r.buf = append(r.buf[:0], p[len(p)-r.capBytes:]...)
		return len(p), nil
	}
	r.buf = append(r.buf, p...)
	if len(r.buf) > r.capBytes {
		excess := len(r.buf) - r.capBytes
		copy(r.buf, r.buf[excess:])
		r.buf = r.buf[:r.capBytes]
	}
	return len(p), nil
}

func (r *shellRingBuffer) TotalWritten() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.totalWritten
}

func (r *shellRingBuffer) SnapshotString() string {
	r.mu.Lock()
	raw := append([]byte(nil), r.buf...)
	r.mu.Unlock()
	return string(trimLeadingIncompleteUTF8(raw))
}

func (r *shellRingBuffer) TailString(maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = shellProgressTailMaxBytes
	}
	r.mu.Lock()
	var raw []byte
	if len(r.buf) <= maxBytes {
		raw = append([]byte(nil), r.buf...)
	} else {
		raw = append([]byte(nil), r.buf[len(r.buf)-maxBytes:]...)
	}
	r.mu.Unlock()
	return string(trimLeadingIncompleteUTF8(raw))
}

func (r *shellRingBuffer) ReadFrom(cursor int64, limitBytes int) (chunk string, nextCursor int64, dropped bool) {
	if limitBytes <= 0 {
		limitBytes = defaultShellOutputLimit
	}
	if limitBytes > maxShellOutputLimit {
		limitBytes = maxShellOutputLimit
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	oldest := r.totalWritten - int64(len(r.buf))
	if cursor < 0 {
		cursor = 0
	}
	if cursor < oldest {
		dropped = true
		cursor = oldest
	}
	if cursor >= r.totalWritten {
		return "", r.totalWritten, dropped
	}

	startIdx := int(cursor - oldest)
	endIdx := startIdx + limitBytes
	if endIdx > len(r.buf) {
		endIdx = len(r.buf)
	}
	slice := append([]byte(nil), r.buf[startIdx:endIdx]...)
	// Trim trailing incomplete UTF-8 rune if we stopped mid-buffer.
	if endIdx < len(r.buf) {
		trimmed := trimTrailingIncompleteUTF8(slice)
		if len(trimmed) > 0 {
			slice = trimmed
			endIdx = startIdx + len(slice)
		}
	}
	nextCursor = oldest + int64(endIdx)
	return string(trimLeadingIncompleteUTF8(slice)), nextCursor, dropped
}

// stderrTagWriter forwards stderr bytes to the shared ring buffer while prefixing
// each non-empty line with ShellStderrLinePrefix ("[stderr] ") so UI cards can tint
// stderr lines in soft red while preserving chronological stdout/stderr ordering.
type stderrTagWriter struct {
	ring        *shellRingBuffer
	mu          sync.Mutex
	atLineStart bool
}

func newStderrTagWriter(ring *shellRingBuffer) *stderrTagWriter {
	return &stderrTagWriter{ring: ring, atLineStart: true}
}

func (w *stderrTagWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	var out []byte
	out = make([]byte, 0, len(p)+len(ShellStderrLinePrefix)*2)
	for _, b := range p {
		if w.atLineStart && b != '\n' && b != '\r' {
			out = append(out, ShellStderrLinePrefix...)
			w.atLineStart = false
		}
		out = append(out, b)
		if b == '\n' {
			w.atLineStart = true
		}
	}
	if _, err := w.ring.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}
func trimLeadingIncompleteUTF8(b []byte) []byte {
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return b
}

func trimTrailingIncompleteUTF8(b []byte) []byte {
	// At most 3 trailing bytes can be an incomplete UTF-8 sequence.
	for i := 1; i <= 3 && i <= len(b); i++ {
		tail := b[len(b)-i:]
		if utf8.RuneStart(tail[0]) {
			if utf8.FullRune(tail) {
				return b
			}
			return b[:len(b)-i]
		}
	}
	return b
}

// ShellSession represents one tracked local shell command (foreground or background).
type ShellSession struct {
	ID         string
	BotID      string
	CallID     string
	ApprovalID string
	Command    string
	CWD        string
	RiskTier   string
	Background bool
	StartedAt  time.Time

	cmd        *exec.Cmd
	procHandle *platformProcessHandle
	buf        *shellRingBuffer
	done       chan struct{}

	mu         sync.Mutex
	status     string // "running" | "exited" | "stopped" | "timed_out"
	exitCode   *int
	finishedAt time.Time
	stopReason string
	stopOnce   sync.Once
}

func (s *ShellSession) Stop(reason string) {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		s.mu.Lock()
		if s.stopReason == "" {
			s.stopReason = reason
		}
		if s.status == "running" {
			if reason == "timed_out" {
				s.status = "timed_out"
			} else {
				s.status = "stopped"
			}
		}
		s.mu.Unlock()
		killPlatformProcessTree(s.cmd, s.procHandle, s.done)
	})
}

func (s *ShellSession) markFinished(err error) {
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	now := time.Now()
	s.mu.Lock()
	if s.status == "running" {
		s.status = "exited"
	}
	cp := code
	s.exitCode = &cp
	s.finishedAt = now
	ph := s.procHandle
	s.mu.Unlock()
	ph.Close()
	close(s.done)
}

func (s *ShellSession) snapshotState() (status string, exitCode *int, elapsedMs int64, running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status = s.status
	running = status == "running"
	if s.exitCode != nil {
		cp := *s.exitCode
		exitCode = &cp
	}
	if !s.finishedAt.IsZero() {
		elapsedMs = s.finishedAt.Sub(s.StartedAt).Milliseconds()
	} else {
		elapsedMs = time.Since(s.StartedAt).Milliseconds()
	}
	return status, exitCode, elapsedMs, running
}

// ShellSessionManager tracks active foreground and background shell sessions and
// guarantees zero-orphan cleanup on manual stop, WS disconnect, logout, or app shutdown.
type ShellSessionManager struct {
	mu       sync.Mutex
	sessions map[string]*ShellSession
}

func NewShellSessionManager() *ShellSessionManager {
	return &ShellSessionManager{
		sessions: make(map[string]*ShellSession),
	}
}

func (m *ShellSessionManager) pruneExpiredLocked(now time.Time) {
	for id, sess := range m.sessions {
		sess.mu.Lock()
		finished := !sess.finishedAt.IsZero() && now.Sub(sess.finishedAt) > shellSessionRetention
		sess.mu.Unlock()
		if finished {
			delete(m.sessions, id)
		}
	}
}

func (m *ShellSessionManager) activeBackgroundCountLocked() int {
	n := 0
	for _, sess := range m.sessions {
		sess.mu.Lock()
		isRunningBg := sess.Background && sess.status == "running"
		sess.mu.Unlock()
		if isRunningBg {
			n++
		}
	}
	return n
}

func (m *ShellSessionManager) CheckBackgroundQuota() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked(time.Now())
	if m.activeBackgroundCountLocked() >= maxConcurrentBgShells {
		return errors.New(ctTf("ct.shell.bg_quota", maxConcurrentBgShells))
	}
	return nil
}

func (m *ShellSessionManager) Register(sess *ShellSession) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked(time.Now())
	if sess.Background && m.activeBackgroundCountLocked() >= maxConcurrentBgShells {
		return errors.New(ctTf("ct.shell.bg_quota", maxConcurrentBgShells))
	}
	m.sessions[sess.ID] = sess
	return nil
}

func (m *ShellSessionManager) Get(sessionID string) *ShellSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked(time.Now())
	return m.sessions[strings.TrimSpace(sessionID)]
}

func (m *ShellSessionManager) GetForOwner(sessionID, botID string) (sess *ShellSession, found bool, forbidden bool) {
	sess = m.Get(sessionID)
	if sess == nil {
		return nil, false, false
	}
	if sess.BotID != "" && strings.TrimSpace(botID) != sess.BotID {
		return nil, true, true
	}
	return sess, true, false
}

func (m *ShellSessionManager) Remove(sessionID string) {
	m.mu.Lock()
	delete(m.sessions, sessionID)
	m.mu.Unlock()
}

func (m *ShellSessionManager) KillSession(sessionID string) (*ShellSession, bool) {
	sess := m.Get(sessionID)
	if sess == nil {
		return nil, false
	}
	sess.Stop("killed")
	<-sess.done
	return sess, true
}

func (m *ShellSessionManager) KillSessionForOwner(sessionID, botID string) (sess *ShellSession, found bool, forbidden bool) {
	sess, found, forbidden = m.GetForOwner(sessionID, botID)
	if !found || forbidden {
		return nil, found, forbidden
	}
	sess.Stop("killed")
	<-sess.done
	return sess, true, false
}

func (m *ShellSessionManager) KillByApprovalID(approvalID string) bool {
	target := strings.TrimSpace(approvalID)
	if target == "" {
		return false
	}
	m.mu.Lock()
	var matched []*ShellSession
	for _, sess := range m.sessions {
		if sess.ApprovalID == target {
			matched = append(matched, sess)
		}
	}
	m.mu.Unlock()
	if len(matched) == 0 {
		return false
	}
	for _, sess := range matched {
		sess.Stop("stopped")
	}
	for _, sess := range matched {
		<-sess.done
	}
	return true
}

func (m *ShellSessionManager) KillByCallID(callID string) bool {
	target := strings.TrimSpace(callID)
	if target == "" {
		return false
	}
	m.mu.Lock()
	var matched []*ShellSession
	for _, sess := range m.sessions {
		if sess.CallID == target {
			matched = append(matched, sess)
		}
	}
	m.mu.Unlock()
	if len(matched) == 0 {
		return false
	}
	for _, sess := range matched {
		sess.Stop("canceled")
	}
	for _, sess := range matched {
		<-sess.done
	}
	return true
}

// CloseAll kills every active foreground and background shell session and waits for
// all process trees to exit so zero orphan processes survive disconnect/logout/shutdown.
func (m *ShellSessionManager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	all := make([]*ShellSession, 0, len(m.sessions))
	for id, sess := range m.sessions {
		all = append(all, sess)
		delete(m.sessions, id)
	}
	m.mu.Unlock()

	for _, sess := range all {
		sess.Stop("shutdown")
	}
	for _, sess := range all {
		<-sess.done
	}
}

func (m *ShellSessionManager) ActiveCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, sess := range m.sessions {
		sess.mu.Lock()
		running := sess.status == "running"
		sess.mu.Unlock()
		if running {
			n++
		}
	}
	return n
}

func resolveShellCWD(cfg ConfigSnapshot, rawCWD string) (absCWD string, relDisplay string, errCode string, errMsg string) {
	dirs := buildAuthorizedDirs(cfg.AuthorizedDirs)
	if len(dirs) == 0 {
		return "", "", "no_authorized_dirs", ctT("ct.shell.no_auth_dirs")
	}
	trimmed := strings.TrimSpace(rawCWD)
	if trimmed != "" {
		res, err := filesecurity.ResolveAndValidateFS(dirs, trimmed, filesecurity.ResolveOptions{
			RequireDir: true,
		})
		if err != nil {
			code, msg := mapFileSecurityError(err)
			return "", "", code, ctTf("ct.shell.cwd_check_fail", msg)
		}
		if errCode, errMsg := verifyExistingShellDir(res.RealPath); errCode != "" {
			return "", "", errCode, errMsg
		}
		return res.RealPath, res.DisplayPath, "", ""
	}

	// Default cwd: first valid authorized directory (resolved via EvalSymlinks).
	for _, d := range dirs {
		res, err := filesecurity.ResolveAndValidateFS(dirs, d.Alias, filesecurity.ResolveOptions{
			RequireDir: true,
		})
		if err == nil && res.RealPath != "" {
			if errCode, _ := verifyExistingShellDir(res.RealPath); errCode == "" {
				return res.RealPath, res.DisplayPath, "", ""
			}
		}
	}
	return "", "", "directory_required", ctT("ct.shell.no_valid_auth_dir")
}

func verifyExistingShellDir(absDir string) (string, string) {
	st, err := os.Stat(absDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "cwd_not_found", ctT("ct.shell.cwd_not_found")
		}
		return "cwd_inaccessible", sanitizeFSError(ctT("ct.fs.action_cwd"), err)
	}
	if !st.IsDir() {
		return "directory_required", ctT("ct.shell.cwd_not_dir")
	}
	return "", ""
}

var shellEnvBlockedPrefixes = []string{
	"AWS_",
	"OPENAI_",
	"ANTHROPIC_",
	"GEMINI_",
	"GOOGLE_",
	"AZURE_",
	"GITHUB_",
	"GITLAB_",
	"SLACK_",
	"STRIPE_",
	"FAIRY_",
	"VALKEY_",
	"DYLD_",
	"LD_",
}

var shellEnvBlockedExact = map[string]struct{}{
	"DATABASE_URL":         {},
	"REDIS_URL":            {},
	"PGPASSWORD":           {},
	"MYSQL_PWD":            {},
	"__CFBUNDLEIDENTIFIER": {},
}

var shellEnvBlockedSubstrings = []string{
	"_KEY",
	"_TOKEN",
	"_SECRET",
	"_PASSWORD",
	"_PASSWD",
	"_CREDENTIAL",
	"_PRIVATE",
	"APIKEY",
	"AUTH_TOKEN",
	"SESSION_SECRET",
}

func isSensitiveShellEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return true
	}
	if _, exact := shellEnvBlockedExact[upper]; exact {
		return true
	}
	for _, prefix := range shellEnvBlockedPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	for _, sub := range shellEnvBlockedSubstrings {
		if strings.Contains(upper, sub) {
			return true
		}
	}
	return false
}

var shellScratchSweepOnce sync.Once

// prepareShellScratchDir returns an app-owned temporary scratch directory for child shell
// processes (TMPDIR/TMP/TEMP) and schedules a once-per-process cleanup of entries older than 7 days.
func prepareShellScratchDir() string {
	base, err := os.UserCacheDir()
	sharedFallback := false
	if err != nil || strings.TrimSpace(base) == "" {
		base = os.TempDir()
		sharedFallback = true
	}
	dir := ensureShellScratchDir(base, sharedFallback)
	if dir == "" {
		return ""
	}
	shellScratchSweepOnce.Do(func() {
		go pruneOldScratchEntries(dir, shellScratchRetention, time.Now())
	})
	return dir
}

// ensureShellScratchDir creates and verifies the app-owned scratch directory using Lstat
// (rejecting symlinks and wrong owners under shared /tmp fallbacks).
func ensureShellScratchDir(base string, sharedFallback bool) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return ""
	}
	parentName := "fairy"
	if sharedFallback {
		parentName = shellFallbackUserDirName()
	}
	parent := filepath.Join(base, parentName)
	if err := os.Mkdir(parent, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return ""
	}
	if !verifySafeDirOwned(parent, sharedFallback) {
		return ""
	}
	dir := filepath.Join(parent, "shell-scratch")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return ""
	}
	if !verifySafeDirOwned(dir, sharedFallback) {
		return ""
	}
	return dir
}

// pruneOldScratchEntries removes files and subdirectories inside dir whose ModTime is older than maxAge.
// Directory-level and child-level symlinks are never traversed or passed to os.RemoveAll.
func pruneOldScratchEntries(dir string, maxAge time.Duration, now time.Time) {
	if strings.TrimSpace(dir) == "" || maxAge <= 0 {
		return
	}
	if !verifySafeDirOwned(dir, false) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-maxAge)
	for _, ent := range entries {
		childPath := filepath.Join(dir, ent.Name())
		linfo, lErr := os.Lstat(childPath)
		if lErr != nil {
			continue
		}
		if !linfo.ModTime().Before(cutoff) {
			continue
		}
		if ent.Type()&os.ModeSymlink != 0 || linfo.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(childPath)
			continue
		}
		_ = os.RemoveAll(childPath)
	}
}

// sanitizeShellEnv removes sensitive credential, token, secret, database, dynamic-loader, and
// macOS __CFBundleIdentifier environment variables before spawning child shell processes while
// keeping safe runtime vars (PATH, HOME, LANG, etc.).
func sanitizeShellEnv(environ []string) []string {
	return sanitizeShellEnvWithScratch(environ, "")
}

func sanitizeShellEnvWithScratch(environ []string, scratchDir string) []string {
	out := make([]string, 0, len(environ)+3)
	for _, entry := range environ {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		key := entry[:idx]
		if isSensitiveShellEnvKey(key) {
			continue
		}
		if scratchDir != "" {
			upper := strings.ToUpper(strings.TrimSpace(key))
			if upper == "TMPDIR" || upper == "TMP" || upper == "TEMP" {
				continue
			}
		}
		out = append(out, entry)
	}
	if scratchDir != "" {
		out = append(out,
			"TMPDIR="+scratchDir,
			"TMP="+scratchDir,
			"TEMP="+scratchDir,
		)
	}
	return out
}

func (e *Executor) execShellExec(
	ctx context.Context,
	cfg ConfigSnapshot,
	req protocol.WSToolInvokePayload,
	onProgress func(protocol.WSToolProgressPayload),
) protocol.WSToolResultPayload {
	if !cfg.AllowShellExec {
		return failResult(req, "permission_denied", ctT("ct.shell.disabled"))
	}

	var args shellExecInput
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			return failResult(req, "invalid_args", ctTf("ct.shell.exec_invalid_args", err))
		}
	}
	args.Command = strings.TrimSpace(args.Command)
	if args.Command == "" {
		return failResult(req, "invalid_args", ctT("ct.shell.missing_command"))
	}

	// Local defense-in-depth risk classification via shared/shellrisk.
	analysis := shellrisk.Analyze(args.Command)
	hasApproval := strings.TrimSpace(req.ApprovalID) != "" && strings.TrimSpace(req.ApprovalToken) != ""

	// Hard Red Line #3 (client-side defense-in-depth):
	// When ConfirmHighRiskShell is true, high_risk commands NEVER run without explicit approval token.
	if analysis.Tier == shellrisk.TierHighRisk && cfg.ConfirmHighRiskShell && !hasApproval {
		return failResult(req, "high_risk_approval_required", ctT("ct.shell.high_risk_approval"))
	}
	// Hard Red Line #2 (client-side defense-in-depth):
	// In tiered mode, shell_exec never supports remember-for-turn and always requires explicit approval.
	if cfg.PermissionMode.Normalize() != protocol.ClientPermissionAllowAll && !hasApproval {
		return failResult(req, "approval_required", ctT("ct.shell.approval_required"))
	}

	absCWD, relCWD, cwdErrCode, cwdErrMsg := resolveShellCWD(cfg, args.CWD)
	if cwdErrCode != "" {
		return failResult(req, cwdErrCode, cwdErrMsg)
	}

	timeoutSec := args.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = defaultShellTimeoutSeconds
	}
	if timeoutSec > maxShellTimeoutSeconds {
		timeoutSec = maxShellTimeoutSeconds
	}

	cmd, shellName, err := buildPlatformShellCommand(args.Shell, args.Command)
	if err != nil {
		return failResult(req, "shell_unavailable", err.Error())
	}
	cmd.Dir = absCWD
	cmd.Env = sanitizeShellEnvWithScratch(os.Environ(), prepareShellScratchDir())

	ring := newShellRingBuffer(shellRingBufferCapBytes)
	cmd.Stdout = ring
	cmd.Stderr = newStderrTagWriter(ring)

	sess := &ShellSession{
		ID:         "sh_" + uuid.NewString()[:8],
		BotID:      strings.TrimSpace(req.BotID),
		CallID:     strings.TrimSpace(req.CallID),
		ApprovalID: strings.TrimSpace(req.ApprovalID),
		Command:    args.Command,
		CWD:        relCWD,
		RiskTier:   string(analysis.Tier),
		Background: args.Background,
		StartedAt:  time.Now(),
		cmd:        cmd,
		buf:        ring,
		done:       make(chan struct{}),
		status:     "running",
	}

	if args.Background {
		if qErr := e.shells.CheckBackgroundQuota(); qErr != nil {
			return failResult(req, "session_limit_exceeded", qErr.Error())
		}
	}

	if err := cmd.Start(); err != nil {
		return failResult(req, "exec_start_failed", sanitizeFSError(ctT("ct.fs.action_start_proc"), err))
	}
	sess.procHandle = attachPlatformProcessHandle(cmd)

	// Reap child process in dedicated goroutine.
	go func() {
		waitErr := cmd.Wait()
		sess.markFinished(waitErr)
	}()

	// Register AFTER cmd.Start() so cmd.Process is immutably published under m.mu (race-free).
	if regErr := e.shells.Register(sess); regErr != nil {
		sess.Stop("quota_exceeded")
		<-sess.done
		return failResult(req, "session_limit_exceeded", regErr.Error())
	}

	// Background mode: return session handle immediately and keep session tracked until killed/exited.
	if args.Background {
		// Brief yield to catch instant startup failures (e.g. syntax error in 10ms) while staying snappy.
		summary := ctTf("ct.shell.bg_started", sess.ID, shellName)
		payload, _ := json.Marshal(map[string]any{
			"ok":              true,
			"session_id":      sess.ID,
			"status":          "running",
			"cwd":             relCWD,
			"shell":           shellName,
			"shell_risk_tier": string(analysis.Tier),
			"summary":         summary,
		})
		return protocol.WSToolResultPayload{
			CallID:        req.CallID,
			ApprovalID:    req.ApprovalID,
			ToolName:      req.ToolName,
			OK:            true,
			Summary:       summary,
			Content:       string(payload),
			SessionID:     sess.ID,
			ShellRiskTier: string(analysis.Tier),
			DurationMs:    time.Since(sess.StartedAt).Milliseconds(),
		}
	}

	// Foreground mode: stream throttled 250ms tool_progress until process exits, times out, or is canceled/stopped.
	defer e.shells.Remove(sess.ID)

	silentHeartbeat := e.shellSilentHeartbeatInterval
	if silentHeartbeat <= 0 {
		silentHeartbeat = shellSilentHeartbeatInterval
	}

	progressInterval := e.shellProgressInterval
	if progressInterval <= 0 {
		progressInterval = shellProgressInterval
	}
	if silentHeartbeat < progressInterval {
		progressInterval = silentHeartbeat
	}
	progressTicker := time.NewTicker(progressInterval)
	defer progressTicker.Stop()

	timeoutTimer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer timeoutTimer.Stop()

	var lastReportedBytes int64 = -1
	lastEmit := sess.StartedAt
	emitProgress := func(force bool) {
		if onProgress == nil {
			return
		}
		now := time.Now()
		written := ring.TotalWritten()
		if !force && written == lastReportedBytes {
			if now.Sub(lastEmit) < silentHeartbeat {
				return
			}
		}
		lastReportedBytes = written
		lastEmit = now
		onProgress(protocol.WSToolProgressPayload{
			CallID:     req.CallID,
			ApprovalID: req.ApprovalID,
			ToolName:   req.ToolName,
			Status:     "running",
			OutputTail: StripANSI(ring.TailString(shellProgressTailMaxBytes)),
			ElapsedMs:  now.Sub(sess.StartedAt).Milliseconds(),
		})
	}

	var stoppedReason string
WaitLoop:
	for {
		select {
		case <-sess.done:
			break WaitLoop
		case <-progressTicker.C:
			emitProgress(false)
		case <-ctx.Done():
			stoppedReason = "canceled"
			sess.Stop("canceled")
			<-sess.done
			break WaitLoop
		case <-timeoutTimer.C:
			stoppedReason = "timed_out"
			sess.Stop("timed_out")
			<-sess.done
			break WaitLoop
		}
	}

	status, exitCode, durMs, _ := sess.snapshotState()

	// Emit one final progress snapshot if output arrived after the last tick and run was not externally stopped/killed/canceled/timed out.
	if stoppedReason == "" && status != "stopped" && status != "killed" && status != "timed_out" && ring.TotalWritten() > lastReportedBytes && ring.TotalWritten() > 0 {
		emitProgress(true)
	}
	rawOut := StripANSI(ring.SnapshotString())
	truncatedContent, contentTruncated := TruncateUTF83070(rawOut, MaxLocalRawOutputRunes)
	outputPreview, previewTruncated := TruncateUTF83070(rawOut, shellOutputPreviewMaxRunes)
	anyTruncated := contentTruncated || previewTruncated

	if stoppedReason == "timed_out" || status == "timed_out" {
		msg := ctTf("ct.shell.timeout", timeoutSec)
		if truncatedContent == "" {
			truncatedContent = msg
		}
		return protocol.WSToolResultPayload{
			CallID:          req.CallID,
			ApprovalID:      req.ApprovalID,
			ToolName:        req.ToolName,
			OK:              false,
			ErrorCode:       "timeout",
			ErrorMessage:    msg,
			Summary:         msg,
			Content:         truncatedContent,
			ExitCode:        exitCode,
			ShellRiskTier:   string(analysis.Tier),
			OutputPreview:   outputPreview,
			OutputTruncated: anyTruncated,
			DurationMs:      durMs,
		}
	}

	if stoppedReason == "canceled" || status == "stopped" {
		msg := ctT("ct.shell.stopped_msg")
		if truncatedContent == "" {
			truncatedContent = msg
		}
		return protocol.WSToolResultPayload{
			CallID:          req.CallID,
			ApprovalID:      req.ApprovalID,
			ToolName:        req.ToolName,
			OK:              false,
			ErrorCode:       "stopped",
			ErrorMessage:    msg,
			Summary:         ctT("ct.shell.stopped_summary"),
			Content:         truncatedContent,
			ExitCode:        exitCode,
			ShellRiskTier:   string(analysis.Tier),
			OutputPreview:   outputPreview,
			OutputTruncated: anyTruncated,
			DurationMs:      durMs,
		}
	}

	codeVal := 0
	if exitCode != nil {
		codeVal = *exitCode
	}
	if codeVal != 0 {
		msg := ctTf("ct.shell.failed_exit", codeVal, durMs)
		if truncatedContent == "" {
			truncatedContent = msg
		}
		return protocol.WSToolResultPayload{
			CallID:          req.CallID,
			ApprovalID:      req.ApprovalID,
			ToolName:        req.ToolName,
			OK:              false,
			ErrorCode:       "non_zero_exit",
			ErrorMessage:    msg,
			Summary:         msg,
			Content:         truncatedContent,
			ExitCode:        exitCode,
			ShellRiskTier:   string(analysis.Tier),
			OutputPreview:   outputPreview,
			OutputTruncated: anyTruncated,
			DurationMs:      durMs,
		}
	}

	summary := ctTf("ct.shell.ok_exit", durMs)
	if truncatedContent == "" {
		truncatedContent = ctT("ct.shell.no_output")
	}
	return protocol.WSToolResultPayload{
		CallID:          req.CallID,
		ApprovalID:      req.ApprovalID,
		ToolName:        req.ToolName,
		OK:              true,
		Summary:         summary,
		Content:         truncatedContent,
		ExitCode:        exitCode,
		ShellRiskTier:   string(analysis.Tier),
		OutputPreview:   outputPreview,
		OutputTruncated: anyTruncated,
		DurationMs:      durMs,
	}
}

func (e *Executor) execShellOutput(_ context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if !cfg.AllowShellExec {
		return failResult(req, "permission_denied", ctT("ct.shell.not_enabled"))
	}
	var args shellOutputInput
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			return failResult(req, "invalid_args", ctTf("ct.shell.output_invalid_args", err))
		}
	}
	args.SessionID = strings.TrimSpace(args.SessionID)
	if args.SessionID == "" {
		return failResult(req, "invalid_args", ctT("ct.shell.missing_session_id"))
	}

	sess, found, forbidden := e.shells.GetForOwner(args.SessionID, req.BotID)
	if forbidden {
		return failResult(req, "permission_denied", ctT("ct.shell.output_forbidden"))
	}
	if !found {
		return failResult(req, "session_not_found", ctTf("ct.shell.session_not_found", args.SessionID))
	}

	chunk, nextCursor, dropped := sess.buf.ReadFrom(args.Cursor, args.LimitBytes)
	chunk = StripANSI(chunk)
	status, exitCode, elapsedMs, running := sess.snapshotState()

	payload, _ := json.Marshal(map[string]any{
		"ok":             true,
		"session_id":     sess.ID,
		"status":         status,
		"running":        running,
		"exit_code":      exitCode,
		"cursor":         args.Cursor,
		"next_cursor":    nextCursor,
		"truncated_head": dropped,
		"output":         chunk,
		"elapsed_ms":     elapsedMs,
	})
	return protocol.WSToolResultPayload{
		CallID:     req.CallID,
		ApprovalID: req.ApprovalID,
		ToolName:   req.ToolName,
		OK:         true,
		Summary:    ctTf("ct.shell.output_summary", sess.ID, status),
		Content:    string(payload),
		SessionID:  sess.ID,
		ExitCode:   exitCode,
		DurationMs: elapsedMs,
	}
}

func (e *Executor) execShellKill(_ context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if !cfg.AllowShellExec {
		return failResult(req, "permission_denied", ctT("ct.shell.not_enabled"))
	}
	var args shellKillInput
	if len(req.Arguments) > 0 {
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			return failResult(req, "invalid_args", ctTf("ct.shell.kill_invalid_args", err))
		}
	}
	args.SessionID = strings.TrimSpace(args.SessionID)
	if args.SessionID == "" {
		return failResult(req, "invalid_args", ctT("ct.shell.missing_session_id"))
	}

	sess, found, forbidden := e.shells.KillSessionForOwner(args.SessionID, req.BotID)
	if forbidden {
		return failResult(req, "permission_denied", ctT("ct.shell.kill_forbidden"))
	}
	if !found {
		return failResult(req, "session_not_found", ctTf("ct.shell.kill_not_found", args.SessionID))
	}
	status, exitCode, elapsedMs, _ := sess.snapshotState()
	summary := ctTf("ct.shell.kill_summary", sess.ID)
	payload, _ := json.Marshal(map[string]any{
		"ok":         true,
		"session_id": sess.ID,
		"stopped":    true,
		"status":     status,
		"exit_code":  exitCode,
		"elapsed_ms": elapsedMs,
	})
	return protocol.WSToolResultPayload{
		CallID:     req.CallID,
		ApprovalID: req.ApprovalID,
		ToolName:   req.ToolName,
		OK:         true,
		Summary:    summary,
		Content:    string(payload),
		SessionID:  sess.ID,
		ExitCode:   exitCode,
		DurationMs: elapsedMs,
	}
}
