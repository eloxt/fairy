package clienttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"

	"github.com/eloxt/fairy/shared/filesecurity"
	"github.com/eloxt/fairy/shared/protocol"
)

var (
	ErrUnsafeURLScheme      error = &localizedSentinelError{key: "ct.open.err_unsafe_url"}
	ErrNoAuthorizedDirs     error = &localizedSentinelError{key: "ct.open.err_no_auth_dirs"}
	ErrOutsideAuthorizedDir error = &localizedSentinelError{key: "ct.open.err_outside_dir"}
	ErrSensitiveFileBlocked error = &localizedSentinelError{key: "ct.files.sensitive_blocked"}
)

const MaxOpenAppNameRunes = 128

// AuthorizedDirAlias maps a zero-privacy disambiguated top-level folder alias
// (e.g. "Projects", "Projects (2)") back to its local absolute directory path.
type AuthorizedDirAlias struct {
	Alias string
	Dir   string
}

// SanitizeTopLevelDirAlias extracts only the sanitized top-level folder base name,
// strictly stripping any path separators, drive prefixes, home prefixes, control chars, or traversal tokens.
func SanitizeTopLevelDirAlias(absDir string) string {
	trimmed := strings.TrimSpace(absDir)
	if trimmed == "" {
		return ""
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	norm = strings.TrimRight(norm, "/")
	if norm == "" {
		return ""
	}
	idx := strings.LastIndex(norm, "/")
	base := norm
	if idx >= 0 {
		base = norm[idx+1:]
	}
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, `/\:`) || strings.HasPrefix(base, "~") {
		return ""
	}
	var b strings.Builder
	for _, r := range base {
		if r < 32 || r == 127 {
			continue
		}
		b.WriteRune(r)
	}
	res := strings.TrimSpace(b.String())
	if runes := []rune(res); len(runes) > 64 {
		res = string(runes[:64])
	}
	return res
}

// AssignAuthorizedDirAliases assigns deterministic, collision-disambiguated top-level
// aliases ("Projects", "Projects (2)", ...) shared between cloud capability reporting
// and local path resolution.
func AssignAuthorizedDirAliases(dirs []string) []AuthorizedDirAlias {
	if len(dirs) == 0 {
		return nil
	}
	out := make([]AuthorizedDirAlias, 0, len(dirs))
	counts := make(map[string]int, len(dirs))
	for _, dir := range dirs {
		base := SanitizeTopLevelDirAlias(dir)
		if base == "" {
			continue
		}
		counts[base]++
		alias := base
		if counts[base] > 1 {
			alias = fmt.Sprintf("%s (%d)", base, counts[base])
		}
		out = append(out, AuthorizedDirAlias{Alias: alias, Dir: dir})
	}
	return out
}

// ValidateOpenResourceAppName enforces strict argument safety on application names
// before launching (<= 128 runes, no leading '-', no ASCII control characters, no shell/path metachars).
func ValidateOpenResourceAppName(raw string) (string, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", errors.New(ctT("ct.open.err_app_empty"))
	}
	if utf8.RuneCountInString(target) > MaxOpenAppNameRunes {
		return "", errors.New(ctTf("ct.open.err_app_too_long", MaxOpenAppNameRunes))
	}
	if strings.HasPrefix(target, "-") {
		return "", errors.New(ctT("ct.open.err_app_dash"))
	}
	for _, r := range target {
		if r < 0x20 || r == 0x7F {
			return "", errors.New(ctT("ct.open.err_app_ctrl"))
		}
	}
	if strings.ContainsAny(target, `/\;|&$<>`+"`") || strings.Contains(target, "..") {
		return "", errors.New(ctT("ct.open.err_app_illegal"))
	}
	return target, nil
}

// ValidateOpenResourceURL enforces a strict protocol allowlist (http, https only — aligned with server)
// and rejects dangerous schemes (javascript:, file:, data:, mailto:, vbscript:, smb:, ssh:)
// as well as userinfo spoofing URLs (https://trusted.com@evil.com).
func ValidateOpenResourceURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ErrUnsafeURLScheme
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return "", errors.New(ctT("ct.open.err_url_ctrl"))
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", ErrUnsafeURLScheme
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	switch scheme {
	case "http", "https":
		if u.User != nil {
			return "", errors.New(ctT("ct.open.err_url_userinfo"))
		}
		if strings.TrimSpace(u.Hostname()) == "" {
			return "", ErrUnsafeURLScheme
		}
		return u.String(), nil
	default:
		return "", ErrUnsafeURLScheme
	}
}

// IsSensitivePath checks whether any path segment or filename matches the unbypassable
// credential/secret blocklist (even in allow_all mode), delegating to shared/filesecurity.
func IsSensitivePath(p string) bool {
	if blocked, _ := filesecurity.CheckSensitivePath(p); blocked {
		return true
	}
	base := strings.ToLower(filepath.Base(filepath.Clean(p)))
	return base == "fairy_cache.db" || base == "fairy_cache.db-wal" || base == "fairy_cache.db-shm"
}

// ResolveAuthorizedLocalPath validates rawPath against authorizedDirs with dual-end EvalSymlinks
// via shared/filesecurity to prevent ../ traversal, symlink escapes, prefix collisions, UNC paths,
// and sensitive credential access.
func ResolveAuthorizedLocalPath(rawPath string, authorizedDirs []string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", errors.New(ctT("ct.open.err_path_empty"))
	}
	if len(authorizedDirs) == 0 {
		return "", ErrNoAuthorizedDirs
	}
	if IsSensitivePath(trimmed) {
		return "", ErrSensitiveFileBlocked
	}
	dirs := buildAuthorizedDirs(authorizedDirs)
	resolved, err := filesecurity.ResolveAndValidateFS(dirs, trimmed, filesecurity.ResolveOptions{AllowNonExistent: false})
	if err != nil {
		switch {
		case errors.Is(err, filesecurity.ErrNoAuthorizedDirs):
			return "", ErrNoAuthorizedDirs
		case errors.Is(err, filesecurity.ErrSensitiveFileBlocked):
			return "", ErrSensitiveFileBlocked
		case errors.Is(err, filesecurity.ErrPathOutsideAuthorizedDirs), errors.Is(err, filesecurity.ErrInvalidPath):
			return "", ErrOutsideAuthorizedDir
		default:
			return "", errors.New(sanitizeFSError(ctT("ct.fs.action_locate"), err))
		}
	}
	if IsSensitivePath(resolved.RealPath) {
		return "", ErrSensitiveFileBlocked
	}
	return resolved.RealPath, nil
}

// ErrAppNotFound indicates the requested application could not be located on this host.
var ErrAppNotFound error = &localizedSentinelError{key: "ct.open.err_app_not_found"}

type nativeResourceOpener struct{}

func (nativeResourceOpener) OpenExternal(rawURL string) error {
	return mygo.Shell.OpenExternal(rawURL)
}

func (nativeResourceOpener) OpenPath(absPath string) error {
	return mygo.Shell.OpenPath(absPath)
}

func (nativeResourceOpener) RevealItem(absPath string) error {
	return mygo.Shell.RevealItem(absPath)
}

func (nativeResourceOpener) LaunchApp(appName string) error {
	want := strings.ToLower(strings.TrimSpace(appName))
	if apps, err := mygo.Shell.InstalledApps(); err == nil {
		for _, a := range apps {
			if strings.EqualFold(strings.TrimSpace(a.Name), want) ||
				strings.EqualFold(strings.TrimSpace(a.ID), want) ||
				strings.EqualFold(strings.TrimSuffix(filepath.Base(a.Path), ".app"), want) {
				return mygo.Shell.LaunchApp(a)
			}
		}
	}
	if runtime.GOOS == "darwin" {
		// Direct argv execution with zero shell interpolation.
		return exec.Command("open", "-a", appName).Run()
	}
	return fmt.Errorf("%w「%s」", ErrAppNotFound, appName)
}

func (e *Executor) execOpenResource(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "canceled",
			ErrorMessage: ctT("ct.open.canceled"),
		}
	}
	if !cfg.AllowOpenResource {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "disabled",
			ErrorMessage: ctT("ct.open.disabled"),
		}
	}
	// Defense-in-depth (P1-1): in local tiered mode, unconditionally require a non-empty approval_id.
	// Never trust remote WS frame permission_mode to bypass local tiered authorization.
	if cfg.PermissionMode.Normalize() == protocol.ClientPermissionTiered && strings.TrimSpace(req.ApprovalID) == "" {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "approval_required",
			ErrorMessage: ctT("ct.open.approval"),
		}
	}

	var args struct {
		Action string `json:"action"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "invalid_arguments",
			ErrorMessage: ctT("ct.open.invalid_args"),
		}
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	target := strings.TrimSpace(args.Target)
	if target == "" {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "invalid_arguments",
			ErrorMessage: ctT("ct.open.target_empty"),
		}
	}

	switch action {
	case "url":
		safeURL, err := ValidateOpenResourceURL(target)
		if err != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "unsafe_url",
				ErrorMessage: err.Error(),
			}
		}
		if err := e.deps.Resource.OpenExternal(safeURL); err != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "open_failed",
				ErrorMessage: sanitizeFSError(ctT("ct.fs.action_open_url"), err),
			}
		}
		displayHost := safeURL
		if u, uErr := url.Parse(safeURL); uErr == nil && u.Host != "" {
			displayHost = u.Host
		}
		return protocol.WSToolResultPayload{
			CallID:     req.CallID,
			ApprovalID: req.ApprovalID,
			ToolName:   "open_resource",
			OK:         true,
			Summary:    ctTf("ct.open.url_summary", displayHost),
		}

	case "file", "reveal":
		resolved, err := ResolveAuthorizedLocalPath(target, cfg.AuthorizedDirs)
		if err != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "path_denied",
				ErrorMessage: err.Error(),
			}
		}
		displayReveal := filepath.Base(resolved)
		if dirs := buildAuthorizedDirs(cfg.AuthorizedDirs); len(dirs) > 0 {
			if info, rErr := filesecurity.ResolveAndValidateFS(dirs, resolved, filesecurity.ResolveOptions{AllowNonExistent: false}); rErr == nil && info.DisplayPath != "" {
				displayReveal = info.DisplayPath
			}
		}
		var opErr error
		var summary string
		base := filepath.Base(resolved)
		if action == "reveal" {
			opErr = e.deps.Resource.RevealItem(resolved)
			if e.platform() == "darwin" || e.platform() == "macos" {
				summary = ctTf("ct.open.reveal_finder", base)
			} else {
				summary = ctTf("ct.open.reveal_folder", base)
			}
		} else {
			opErr = e.deps.Resource.OpenPath(resolved)
			summary = ctTf("ct.open.file_summary", base)
		}
		if opErr != nil {
			actionLabel := ctT("ct.fs.action_open_file")
			if action == "reveal" {
				actionLabel = ctT("ct.fs.action_reveal_file")
			}
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "open_failed",
				ErrorMessage: sanitizeFSError(actionLabel, opErr),
			}
		}
		return protocol.WSToolResultPayload{
			CallID:     req.CallID,
			ApprovalID: req.ApprovalID,
			ToolName:   "open_resource",
			OK:         true,
			Summary:    summary,
			RevealPath: displayReveal,
		}

	case "app":
		safeApp, appErr := ValidateOpenResourceAppName(target)
		if appErr != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "unsafe_app",
				ErrorMessage: appErr.Error(),
			}
		}
		if err := e.deps.Resource.LaunchApp(safeApp); err != nil {
			msg := sanitizeFSError(ctT("ct.fs.action_launch_app"), err)
			if errors.Is(err, ErrAppNotFound) {
				msg = ctTf("ct.open.app_not_found_named", safeApp)
			}
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "launch_failed",
				ErrorMessage: msg,
			}
		}
		return protocol.WSToolResultPayload{
			CallID:     req.CallID,
			ApprovalID: req.ApprovalID,
			ToolName:   "open_resource",
			OK:         true,
			Summary:    ctTf("ct.open.app_summary", safeApp),
		}

	default:
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "invalid_arguments",
			ErrorMessage: ctTf("ct.open.unsupported_action", args.Action),
		}
	}
}
