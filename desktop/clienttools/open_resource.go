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

	"github.com/egoist/mygo"

	"github.com/eloxt/fairy/shared/protocol"
)

var (
	ErrUnsafeURLScheme      = errors.New("不支持或存在安全风险的链接协议，仅允许 http/https/mailto")
	ErrNoAuthorizedDirs     = errors.New("尚未在设置中添加授权文件夹，无法访问本地路径")
	ErrOutsideAuthorizedDir = errors.New("目标路径不在已授权文件夹范围内，已拒绝访问")
	ErrSensitiveFileBlocked = errors.New("出于账号与密钥安全保护，Fairy 不会打开或访问密钥、证书及环境变量等敏感文件")
)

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

// ValidateOpenResourceURL enforces a strict protocol allowlist (http, https, mailto)
// and rejects dangerous schemes (javascript:, file:, data:, vbscript:, smb:, ssh:)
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
	case "mailto":
		addr := strings.TrimSpace(u.Opaque)
		if addr == "" || !strings.Contains(addr, "@") {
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

	// Support relative paths or <alias>/<subpath> resolution against authorizedDirs.
	candidate := trimmed
	if !filepath.IsAbs(candidate) {
		normSlash := filepath.ToSlash(candidate)
		matched := false
		for _, root := range authorizedDirs {
			alias := filepath.Base(filepath.Clean(root))
			if normSlash == alias {
				candidate = root
				matched = true
				break
			}
			if strings.HasPrefix(normSlash, alias+"/") {
				candidate = filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(normSlash, alias+"/")))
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
	if cfg.PermissionMode.Normalize() == protocol.ClientPermissionTiered && strings.TrimSpace(req.ApprovalID) == "" && req.PermissionMode.Normalize() != protocol.ClientPermissionAllowAll {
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
		if strings.ContainsAny(target, `/\;|&$<>`+"`") || strings.Contains(target, "..") {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ApprovalID:   req.ApprovalID,
				ToolName:     "open_resource",
				OK:           false,
				ErrorCode:    "unsafe_app",
				ErrorMessage: "应用名称包含非法字符，已拒绝启动。",
			}
		}
		if err := e.deps.Resource.LaunchApp(target); err != nil {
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
			Summary:    fmt.Sprintf("已打开应用「%s」", target),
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
