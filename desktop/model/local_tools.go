package model

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/shared/protocol"
)

const DesktopClientAppVersion = "2.4.0"

// LocalToolsConfig stores per-account/per-device local tool preferences in desktop SQLite.
// AuthorizedDirs holds absolute local filesystem paths and is NEVER uploaded to the cloud.
type LocalToolsConfig struct {
	PermissionMode       protocol.ClientPermissionMode `json:"permission_mode"`
	ConfirmHighRiskShell bool                          `json:"confirm_high_risk_shell"`
	AllowScreenCapture   bool                          `json:"allow_screen_capture"`
	AllowClipboard       bool                          `json:"allow_clipboard"`
	AuthorizedDirs       []string                      `json:"authorized_dirs,omitempty"`
	AllowFileWrite       bool                          `json:"allow_file_write"`
	AllowOpenResource    bool                          `json:"allow_open_resource"`
	AllowShellExec       bool                          `json:"allow_shell_exec"`
	QuickChatAutoContext bool                          `json:"quickchat_auto_context"`
	ActionsUnifiedV220   bool                          `json:"actions_unified_v220,omitempty"`
}

// ActionsUnifiedEnabled returns the UI switch state for the V2.20 unified
// "打开文件和运行任务" toggle without silently escalating legacy configs where
// AllowOpenResource or AllowFileWrite was true while AllowShellExec was false.
func (c LocalToolsConfig) ActionsUnifiedEnabled() bool {
	if c.ActionsUnifiedV220 {
		return c.AllowFileWrite && c.AllowOpenResource && c.AllowShellExec
	}
	return c.AllowShellExec
}

// HasLegacyPartialActions reports whether a pre-V2.20 config has partial local
// action permissions enabled (AllowOpenResource or AllowFileWrite) while
// AllowShellExec remains disabled.
func (c LocalToolsConfig) HasLegacyPartialActions() bool {
	return !c.ActionsUnifiedV220 && !c.AllowShellExec && (c.AllowOpenResource || c.AllowFileWrite)
}

func DefaultLocalToolsConfig() LocalToolsConfig {
	return LocalToolsConfig{
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
		AllowScreenCapture:   false,
		AllowClipboard:       false,
		AuthorizedDirs:       nil,
		AllowFileWrite:       false,
		AllowOpenResource:    false,
		AllowShellExec:       false,
		QuickChatAutoContext: true,
	}
}

func NormalizeLocalToolsConfig(cfg LocalToolsConfig) LocalToolsConfig {
	cfg.PermissionMode = cfg.PermissionMode.Normalize()
	if len(cfg.AuthorizedDirs) > 0 {
		seen := make(map[string]struct{}, len(cfg.AuthorizedDirs))
		clean := make([]string, 0, len(cfg.AuthorizedDirs))
		for _, raw := range cfg.AuthorizedDirs {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			c := filepath.Clean(trimmed)
			if _, ok := seen[c]; ok {
				continue
			}
			seen[c] = struct{}{}
			clean = append(clean, c)
		}
		cfg.AuthorizedDirs = clean
	} else {
		cfg.AuthorizedDirs = nil
	}
	return cfg
}

func (c LocalToolsConfig) Clone() LocalToolsConfig {
	out := c
	if len(c.AuthorizedDirs) > 0 {
		out.AuthorizedDirs = append([]string(nil), c.AuthorizedDirs...)
	} else {
		out.AuthorizedDirs = nil
	}
	return out
}

func (c LocalToolsConfig) toExecutorSnapshot() clienttools.ConfigSnapshot {
	return clienttools.ConfigSnapshot{
		PermissionMode:       c.PermissionMode.Normalize(),
		ConfirmHighRiskShell: c.ConfirmHighRiskShell,
		AllowScreenCapture:   c.AllowScreenCapture,
		AllowClipboard:       c.AllowClipboard,
		AuthorizedDirs:       append([]string(nil), c.AuthorizedDirs...),
		AllowFileWrite:       c.AllowFileWrite,
		AllowOpenResource:    c.AllowOpenResource,
		AllowShellExec:       c.AllowShellExec,
	}
}

// sanitizeTopLevelDirAlias delegates to the shared zero-privacy top-level alias sanitizer.
func sanitizeTopLevelDirAlias(absDir string) string {
	return clienttools.SanitizeTopLevelDirAlias(absDir)
}

// BuildClientCapabilities constructs the zero-privacy capability manifest for cloud sync.
// It NEVER includes user home paths, drive letters, or absolute directory paths:
// only capability booleans, permission mode, authorized directory count, and top-level aliases.
func BuildClientCapabilities(cfg LocalToolsConfig, instanceID, platform, appVersion string) protocol.ClientCapabilitiesDTO {
	norm := NormalizeLocalToolsConfig(cfg)
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = runtime.GOOS
	}
	switch plat {
	case "darwin", "macos":
		plat = "macos"
	case "windows", "win32":
		plat = "windows"
	case "linux":
		plat = "linux"
	default:
		plat = "unknown"
	}
	ver := strings.TrimSpace(appVersion)
	if ver == "" {
		ver = DesktopClientAppVersion
	}

	assigned := clienttools.AssignAuthorizedDirAliases(norm.AuthorizedDirs)
	aliases := make([]string, 0, min(len(assigned), 32))
	for _, entry := range assigned {
		aliases = append(aliases, entry.Alias)
		if len(aliases) >= 32 {
			break
		}
	}

	hasDirs := len(norm.AuthorizedDirs) > 0
	return protocol.ClientCapabilitiesDTO{
		InstanceID:           strings.TrimSpace(instanceID),
		Platform:             plat,
		AppVersion:           ver,
		PermissionMode:       norm.PermissionMode.Normalize(),
		ConfirmHighRiskShell: norm.ConfirmHighRiskShell,
		UIRich:               true,
		AskUserQuestion:      true,
		TodoWrite:            true,
		ScreenCapture:        norm.AllowScreenCapture,
		ClipboardRead:        norm.AllowClipboard,
		ClipboardWrite:       norm.AllowClipboard,
		OpenResource:         norm.AllowOpenResource,
		FileRead:             hasDirs,
		FileWrite:            hasDirs && norm.AllowFileWrite,
		ShellExec:            hasDirs && norm.AllowShellExec,
		AuthorizedDirCount:   len(norm.AuthorizedDirs),
		AuthorizedDirAliases: aliases,
	}
}

// FormatLocalDirDisplay renders an absolute directory path with ~/ redaction for Settings UI display.
func FormatLocalDirDisplay(absPath string) string {
	trimmed := strings.TrimSpace(absPath)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	home, err := os.UserHomeDir()
	if err == nil && strings.TrimSpace(home) != "" {
		cleanHome := filepath.Clean(home)
		if cleaned == cleanHome {
			return "~"
		}
		prefix := cleanHome + string(filepath.Separator)
		if strings.HasPrefix(cleaned, prefix) {
			return "~/" + filepath.ToSlash(strings.TrimPrefix(cleaned, prefix))
		}
	}
	return filepath.ToSlash(cleaned)
}

// ClientInstanceID returns the persistent unique desktop device instance ID.
func (s *AppState) ClientInstanceID() string {
	s.mu.RLock()
	id := s.clientInstanceID
	s.mu.RUnlock()
	if id != "" {
		return id
	}
	id = "inst_" + uuid.NewString()
	s.mu.Lock()
	if s.clientInstanceID == "" {
		s.clientInstanceID = id
	} else {
		id = s.clientInstanceID
	}
	s.mu.Unlock()
	if s.Client != nil {
		s.Client.SetClientInstanceID(id)
	}
	return id
}

// CurrentClientCapabilities builds the live zero-privacy capability manifest for this desktop client.
func (s *AppState) CurrentClientCapabilities() protocol.ClientCapabilitiesDTO {
	s.mu.RLock()
	cfg := s.cachedLocalTools.Clone()
	plat := s.wsDeps.Platform
	s.mu.RUnlock()
	return BuildClientCapabilities(cfg, s.ClientInstanceID(), plat, DesktopClientAppVersion)
}

// SetClientToolsDependencies overrides OS tool adapters (primarily for deterministic testing).
func (s *AppState) SetClientToolsDependencies(deps clienttools.Dependencies) {
	s.mu.Lock()
	s.wsDeps = deps
	s.mu.Unlock()
}

// SetClientToolsWSOptions overrides WS transport/heartbeat timings for tests.
func (s *AppState) SetClientToolsWSOptions(httpClient *http.Client, heartbeatInterval time.Duration) {
	s.mu.Lock()
	s.wsHTTPClient = httpClient
	s.wsHeartbeatInterval = heartbeatInterval
	s.mu.Unlock()
}

// LoadLocalToolsForUser hydrates the user's device-local tool settings from SQLite.
func (s *AppState) LoadLocalToolsForUser(userID string) {
	cfg := DefaultLocalToolsConfig()
	if strings.TrimSpace(userID) != "" && s.Store != nil {
		if loaded, err := s.Store.LoadLocalToolsConfig(userID); err == nil {
			cfg = NormalizeLocalToolsConfig(loaded)
		}
	}
	// V2.20 safe migration: legacy configs that already explicitly enabled AllowShellExec
	// unify cleanly into the 3-in-1 toggle with zero privilege escalation. Legacy configs
	// with AllowShellExec == false are NEVER silently escalated.
	migratedUnified := false
	if !cfg.ActionsUnifiedV220 && cfg.AllowShellExec {
		cfg.AllowFileWrite = true
		cfg.AllowOpenResource = true
		cfg.AllowShellExec = true
		cfg.ActionsUnifiedV220 = true
		migratedUnified = true
	}
	if migratedUnified && strings.TrimSpace(userID) != "" && s.Store != nil {
		_ = s.Store.SaveLocalToolsConfig(userID, cfg)
	}
	s.mu.Lock()
	s.cachedLocalTools = cfg.Clone()
	ws := s.wsClient
	exec := s.wsExec
	s.mu.Unlock()

	if (!cfg.AllowShellExec || len(cfg.AuthorizedDirs) == 0) && exec != nil {
		exec.Close()
	}

	s.dispatch(func() {
		if s.LocalTools != nil {
			s.LocalTools.Set(cfg.Clone())
		}
	})
	if ws != nil {
		_ = ws.UpdateCapabilities(s.CurrentClientCapabilities())
	}
}

// UpdateLocalToolsConfig atomically updates the active user's local tool config,
// persists it in desktop SQLite, updates reactive signals, and pushes capabilities_update over WS.
func (s *AppState) UpdateLocalToolsConfig(mutate func(*LocalToolsConfig)) error {
	if mutate == nil {
		return nil
	}
	uid := s.currentUserID()
	s.mu.Lock()
	prevAllowShell := s.cachedLocalTools.AllowShellExec
	prevHadDirs := len(s.cachedLocalTools.AuthorizedDirs) > 0
	next := s.cachedLocalTools.Clone()
	mutate(&next)
	next = NormalizeLocalToolsConfig(next)
	s.cachedLocalTools = next.Clone()
	ws := s.wsClient
	exec := s.wsExec
	s.mu.Unlock()

	if ((prevAllowShell && !next.AllowShellExec) || (prevHadDirs && len(next.AuthorizedDirs) == 0)) && exec != nil {
		exec.Close()
	}

	if uid != "" && s.Store != nil {
		if err := s.Store.SaveLocalToolsConfig(uid, next); err != nil {
			return err
		}
	}
	s.dispatch(func() {
		if s.LocalTools != nil {
			s.LocalTools.Set(next.Clone())
		}
	})
	if ws != nil {
		_ = ws.UpdateCapabilities(s.CurrentClientCapabilities())
	}
	return nil
}

// DisableAllActions revokes all unified local action permissions (file write, open resource,
// and shell exec) and marks the config as V2.20-unified without ever passing through AllowShellExec=true.
func (s *AppState) DisableAllActions() error {
	return s.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
		cfg.AllowFileWrite = false
		cfg.AllowOpenResource = false
		cfg.AllowShellExec = false
		cfg.ActionsUnifiedV220 = true
	})
}

// AddAuthorizedDirs appends one or more local folder paths (deduplicated, normalized) and syncs capabilities.
func (s *AppState) AddAuthorizedDirs(dirs []string) error {
	if len(dirs) == 0 {
		return nil
	}
	return s.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
		for _, d := range dirs {
			trimmed := strings.TrimSpace(d)
			if trimmed == "" {
				continue
			}
			cfg.AuthorizedDirs = append(cfg.AuthorizedDirs, filepath.Clean(trimmed))
		}
	})
}

// RemoveAuthorizedDir removes a directory from the local allowlist and syncs capabilities.
func (s *AppState) RemoveAuthorizedDir(dir string) error {
	target := filepath.Clean(strings.TrimSpace(dir))
	if target == "" {
		return nil
	}
	return s.UpdateLocalToolsConfig(func(cfg *LocalToolsConfig) {
		out := make([]string, 0, len(cfg.AuthorizedDirs))
		for _, existing := range cfg.AuthorizedDirs {
			if filepath.Clean(existing) == target {
				continue
			}
			out = append(out, existing)
		}
		cfg.AuthorizedDirs = out
	})
}

// StartClientToolsWS launches the persistent cloud-client WebSocket channel for the active user.
// Idempotent per user; disconnects any previous user's connection on account switch.
func (s *AppState) StartClientToolsWS(parent context.Context) {
	if parent == nil {
		parent = s.bgCtx
	}
	uid := s.currentUserID()
	if uid == "" || s.Client == nil || strings.TrimSpace(s.Client.BaseURL()) == "" {
		return
	}

	s.mu.Lock()
	if s.wsClient != nil && s.wsUserID == uid {
		s.mu.Unlock()
		return
	}
	prev := s.wsClient
	prevExec := s.wsExec
	deps := s.wsDeps
	wsHTTP := s.wsHTTPClient
	hb := s.wsHeartbeatInterval
	s.wsClient = nil
	s.wsExec = nil
	s.wsUserID = ""
	s.mu.Unlock()

	if prev != nil {
		prev.Close()
	}
	if prevExec != nil {
		prevExec.Close()
	}

	exec := clienttools.NewExecutor(func() clienttools.ConfigSnapshot {
		s.mu.RLock()
		cfg := s.cachedLocalTools.Clone()
		s.mu.RUnlock()
		return cfg.toExecutorSnapshot()
	}, deps)

	if wsHTTP == nil && s.Client != nil {
		// Reuse test/custom HTTPClient transport when provided (e.g., httptest.Server TLS/custom transport);
		// otherwise nil lets WSClient default to mygo/netproxy.Transport().
		if c := s.Client.HTTPClient(); c != nil && c.Transport != nil {
			wsHTTP = &http.Client{Transport: c.Transport}
		}
	}

	wsc := clienttools.NewWSClient(clienttools.WSClientOptions{
		BaseURL:           s.Client.BaseURL(),
		InstanceID:        s.ClientInstanceID(),
		HTTPClient:        wsHTTP,
		HeartbeatInterval: hb,
		GetAccessToken: func(ctx context.Context) (string, error) {
			return s.Client.AccessToken(ctx)
		},
		RefreshToken: func(ctx context.Context) (string, error) {
			return s.Client.ForceRefreshAccessToken(ctx)
		},
		GetCapabilities: func() protocol.ClientCapabilitiesDTO {
			return s.CurrentClientCapabilities()
		},
		GetAcceptLanguage: func() string {
			return AcceptLanguageHeader(ActiveLang())
		},
		OnInvoke: func(ctx context.Context, req protocol.WSToolInvokePayload, onProgress func(protocol.WSToolProgressPayload)) protocol.WSToolResultPayload {
			wrappedProgress := func(prog protocol.WSToolProgressPayload) {
				if strings.TrimSpace(prog.ApprovalID) == "" {
					prog.ApprovalID = req.ApprovalID
				}
				if strings.TrimSpace(prog.CallID) == "" {
					prog.CallID = req.CallID
				}
				if strings.TrimSpace(prog.ToolName) == "" {
					prog.ToolName = req.ToolName
				}
				if onProgress != nil {
					onProgress(prog)
				}
			}
			res := exec.Execute(ctx, req, wrappedProgress)
			if strings.TrimSpace(req.ApprovalID) != "" {
				s.ClearApprovalProgressLocal(req.ApprovalID)
			}
			return res
		},
		OnToolCancel: func(cancel protocol.WSToolCancelPayload) {
			if strings.TrimSpace(cancel.ApprovalID) != "" {
				exec.KillApproval(cancel.ApprovalID)
				s.ClearApprovalProgressLocal(cancel.ApprovalID)
			} else if strings.TrimSpace(cancel.CallID) != "" {
				exec.KillCall(cancel.CallID)
			}
		},
		OnDisconnect: func() {
			exec.Close()
			s.ClearAllApprovalProgress()
		},
		OnConnectedChange: func(connected bool) {
			s.mu.RLock()
			alive := s.bgCtx == nil || s.bgCtx.Err() == nil
			active := s.wsClient != nil
			s.mu.RUnlock()
			if !alive || (!active && !connected) {
				return
			}
			s.dispatch(func() {
				if s.ClientToolsConnected != nil {
					s.ClientToolsConnected.Set(connected)
				}
			})
		},
	})

	s.mu.Lock()
	if s.currentUserIDLocked() != uid || s.bgCtx.Err() != nil {
		s.mu.Unlock()
		exec.Close()
		return
	}
	s.wsClient = wsc
	s.wsExec = exec
	s.wsUserID = uid
	s.mu.Unlock()

	wsc.Start(parent)
}

func (s *AppState) currentUserIDLocked() string {
	return s.cachedUserID
}

// StartClientToolsWSIfReady starts the WS client when authenticated at GateReady.
func (s *AppState) StartClientToolsWSIfReady() {
	if s.cachedGateState() == GateReady {
		s.StartClientToolsWS(s.sessionContext())
	}
}

// KickClientToolsWS immediately wakes the WebSocket reconnect backoff timer when disconnected
// (for example when the desktop window regains focus after sleep/wake or network switch).
func (s *AppState) KickClientToolsWS() {
	if s == nil {
		return
	}
	s.mu.RLock()
	wsc := s.wsClient
	s.mu.RUnlock()
	if wsc != nil {
		wsc.Kick()
	}
}

// StopClientToolsWS immediately closes any active cloud-client WebSocket connection and cleans up.
func (s *AppState) StopClientToolsWS() {
	if !s.stopClientToolsWSSilent() {
		return
	}
	s.dispatch(func() {
		if s.ClientToolsConnected != nil {
			s.ClientToolsConnected.Set(false)
		}
	})
}

func (s *AppState) stopClientToolsWSSilent() bool {
	s.mu.Lock()
	wsc := s.wsClient
	exec := s.wsExec
	s.wsClient = nil
	s.wsExec = nil
	s.wsUserID = ""
	s.mu.Unlock()
	if wsc != nil {
		wsc.Close()
	}
	if exec != nil {
		exec.Close()
	}
	s.ClearAllApprovalProgress()
	return wsc != nil || exec != nil
}

// KillLocalApprovalExec immediately terminates any active local shell process tree associated
// with approvalID (used as defense-in-depth alongside server-side POST /v1/approvals/{id}/stop).
func (s *AppState) KillLocalApprovalExec(approvalID string) bool {
	s.mu.RLock()
	exec := s.wsExec
	s.mu.RUnlock()
	if exec == nil {
		return false
	}
	return exec.KillApproval(approvalID)
}

// ActiveLocalShellCount returns the number of currently running local shell sessions.
func (s *AppState) ActiveLocalShellCount() int {
	s.mu.RLock()
	exec := s.wsExec
	s.mu.RUnlock()
	if exec == nil {
		return 0
	}
	return exec.ActiveShellCount()
}

// ResolveAuthorizedPathForReveal validates a local file or directory path against the active
// user's authorized directories and sensitive blocklist before opening or revealing it in Finder/Explorer.
func (s *AppState) ResolveAuthorizedPathForReveal(rawPath string) (string, error) {
	s.mu.RLock()
	dirs := append([]string(nil), s.cachedLocalTools.AuthorizedDirs...)
	s.mu.RUnlock()
	return clienttools.ResolveAuthorizedLocalPath(rawPath, dirs)
}

// ClientToolsWSConnected reports whether the cloud-client WS channel is currently connected.
func (s *AppState) ClientToolsWSConnected() bool {
	s.mu.RLock()
	wsc := s.wsClient
	s.mu.RUnlock()
	return wsc != nil && wsc.IsConnected()
}

// GetChecklistStates loads persisted local checked states for a checklist ui_widget block.
func (s *AppState) GetChecklistStates(messageID, blockID string) map[string]bool {
	uid := s.currentUserID()
	if uid == "" || s.Store == nil || strings.TrimSpace(messageID) == "" || strings.TrimSpace(blockID) == "" {
		return nil
	}
	res, err := s.Store.GetChecklistStates(uid, messageID, blockID)
	if err != nil {
		return nil
	}
	return res
}

// SetChecklistItemState persists a single checklist item's checked state in desktop SQLite.
func (s *AppState) SetChecklistItemState(messageID, blockID, itemID string, checked bool) error {
	uid := s.currentUserID()
	if uid == "" || s.Store == nil || strings.TrimSpace(messageID) == "" || strings.TrimSpace(blockID) == "" || strings.TrimSpace(itemID) == "" {
		return nil
	}
	return s.Store.SetChecklistItemState(uid, messageID, blockID, itemID, checked)
}
