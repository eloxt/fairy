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

	"github.com/eloxt/fairy/shared/protocol"
)

var (
	ErrUnsafeURLScheme      = errors.New("不支持或存在安全风险的链接协议，仅允许 http/https")
	ErrNoAuthorizedDirs     = errors.New("尚未在设置中添加授权文件夹，无法访问本地路径")
	ErrOutsideAuthorizedDir = errors.New("目标路径不在已授权文件夹范围内，已拒绝访问")
	ErrSensitiveFileBlocked = errors.New("出于账号与密钥安全保护，Fairy 不会打开或访问密钥、证书及环境变量等敏感文件")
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
		return "", errors.New("应用名称不能为空")
	}
	if utf8.RuneCountInString(target) > MaxOpenAppNameRunes {
		return "", fmt.Errorf("应用名称超过最大长度限制（%d 字符）", MaxOpenAppNameRunes)
	}
	if strings.HasPrefix(target, "-") {
		return "", errors.New("应用名称不能以 '-' 开头")
	}
	for _, r := range target {
		if r < 0x20 || r == 0x7F {
			return "", errors.New("应用名称包含非法控制字符")
		}
	}
	if strings.ContainsAny(target, `/\;|&$<>`+"`") || strings.Contains(target, "..") {
		return "", errors.New("应用名称包含非法字符，已拒绝启动。")
	}
	return target, nil
}

var sensitiveDirSegments = map[string]struct{}{
	".ssh":      {},
	".aws":      {},
	".kube":     {},
	".gnupg":    {},
	".docker":   {},
	"keychains": {},
}

var sensitiveExactFilenames = map[string]struct{}{
	".npmrc":           {},
	".netrc":           {},
	"credentials.json": {},
	"fairy.db":         {},
	"fairy_cache.db":   {},
}

var sensitiveExtensions = []string{
	".pem", ".key", ".p12", ".pfx", ".jks", ".kdbx",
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
			return "", errors.New("链接包含非法控制字符")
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
			return "", errors.New("链接包含非法用户信息")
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
// credential/secret blocklist (even in allow_all mode).
func IsSensitivePath(p string) bool {
	cleaned := filepath.Clean(p)
	parts := strings.Split(filepath.ToSlash(cleaned), "/")
	for _, seg := range parts {
		low := strings.ToLower(strings.TrimSpace(seg))
		if low == "" {
			continue
		}
		if _, blocked := sensitiveDirSegments[low]; blocked {
			return true
		}
	}
	base := strings.ToLower(filepath.Base(cleaned))
	if _, blocked := sensitiveExactFilenames[base]; blocked {
		return true
	}
	if base == ".env" || (strings.HasPrefix(base, ".env.") &&
		base != ".env.example" && base != ".env.sample" && base != ".env.template") {
		return true
	}
	if strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") || strings.HasPrefix(base, "id_ecdsa") {
		return true
	}
	if strings.HasPrefix(base, "service-account") && strings.HasSuffix(base, ".json") {
		return true
	}
	if strings.Contains(base, "secret") && strings.HasSuffix(base, ".json") {
		return true
	}
	for _, ext := range sensitiveExtensions {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

// ResolveAuthorizedLocalPath validates rawPath against authorizedDirs with dual-end EvalSymlinks
// to prevent ../ traversal, symlink escapes, UNC remote paths, and sensitive credential access.
func ResolveAuthorizedLocalPath(rawPath string, authorizedDirs []string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", errors.New("本地路径不能为空")
	}
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, "//") {
		return "", ErrOutsideAuthorizedDir
	}
	if len(authorizedDirs) == 0 {
		return "", ErrNoAuthorizedDirs
	}

	// Support relative paths or <alias>/<subpath> resolution against disambiguated authorizedDirs aliases
	// (e.g. "Projects" vs "Projects (2)"), matching BuildClientCapabilities identically.
	candidate := trimmed
	if !filepath.IsAbs(candidate) {
		normSlash := filepath.ToSlash(candidate)
		matched := false
		for _, entry := range AssignAuthorizedDirAliases(authorizedDirs) {
			if normSlash == entry.Alias {
				candidate = entry.Dir
				matched = true
				break
			}
			if strings.HasPrefix(normSlash, entry.Alias+"/") {
				candidate = filepath.Join(entry.Dir, filepath.FromSlash(strings.TrimPrefix(normSlash, entry.Alias+"/")))
				matched = true
				break
			}
		}
		if !matched {
			candidate = filepath.Join(authorizedDirs[0], filepath.FromSlash(normSlash))
		}
	}

	absTarget, err := filepath.Abs(filepath.Clean(candidate))
	if err != nil {
		return "", ErrOutsideAuthorizedDir
	}
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return "", fmt.Errorf("无法定位目标文件：%w", err)
	}
	if IsSensitivePath(absTarget) || IsSensitivePath(realTarget) {
		return "", ErrSensitiveFileBlocked
	}

	for _, dir := range authorizedDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		absRoot, rErr := filepath.Abs(filepath.Clean(dir))
		if rErr != nil {
			continue
		}
		realRoot, rErr := filepath.EvalSymlinks(absRoot)
		if rErr != nil {
			continue
		}
		rel, relErr := filepath.Rel(realRoot, realTarget)
		if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return realTarget, nil
		}
	}
	return "", ErrOutsideAuthorizedDir
}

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
	return fmt.Errorf("未找到已安装的应用「%s」", appName)
}

func (e *Executor) execOpenResource(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "canceled",
			ErrorMessage: "打开资源已取消。",
		}
	}
	if !cfg.AllowOpenResource {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "disabled",
			ErrorMessage: "本机工具设置中尚未开启「允许打开网页、本地文件和应用」。",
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
			ErrorMessage: "当前处于分级授权模式，打开外部资源前需要先确认。",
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
			ErrorMessage: "打开资源参数格式无效。",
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
			ErrorMessage: "打开目标不能为空。",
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
				ErrorMessage: fmt.Sprintf("打开网页失败：%v", err),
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
			Summary:    fmt.Sprintf("已打开网页「%s」", displayHost),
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
		var opErr error
		var summary string
		base := filepath.Base(resolved)
		if action == "reveal" {
			opErr = e.deps.Resource.RevealItem(resolved)
			if e.platform() == "darwin" || e.platform() == "macos" {
				summary = fmt.Sprintf("已在访达中定位「%s」", base)
			} else {
				summary = fmt.Sprintf("已在文件夹中定位「%s」", base)
			}
		} else {
			opErr = e.deps.Resource.OpenPath(resolved)
			summary = fmt.Sprintf("已打开文件「%s」", base)
		}
		if opErr != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "open_failed",
				ErrorMessage: fmt.Sprintf("打开本地文件失败：%v", opErr),
			}
		}
		return protocol.WSToolResultPayload{
			CallID:     req.CallID,
			ApprovalID: req.ApprovalID,
			ToolName:   "open_resource",
			OK:         true,
			Summary:    summary,
			RevealPath: resolved,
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
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "launch_failed",
				ErrorMessage: fmt.Sprintf("启动应用失败：%v", err),
			}
		}
		return protocol.WSToolResultPayload{
			CallID:     req.CallID,
			ApprovalID: req.ApprovalID,
			ToolName:   "open_resource",
			OK:         true,
			Summary:    fmt.Sprintf("已打开应用「%s」", safeApp),
		}

	default:
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "open_resource",
			OK:           false,
			ErrorCode:    "invalid_arguments",
			ErrorMessage: fmt.Sprintf("不支持的打开动作：%s", args.Action),
		}
	}
}
