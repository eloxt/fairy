package quickchat

import (
	"encoding/base64"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	truncatedMiddleMarker = "\n…[truncated]…\n"
	redactedPathToken     = "<redacted-path>"
	redactedSecretToken   = "<redacted-secret>"
)

var (
	unixHomePathRe    = regexp.MustCompile(`(?i)/(?:Users|home|Volumes)/[^\s"'<>|]+`)
	unixVarTmpPathRe  = regexp.MustCompile(`(?i)/(?:private/)?(?:var/folders|tmp)/[^\s"'<>|]+`)
	windowsUserPathRe = regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\s"'<>|]+`)
	windowsAnyPathRe  = regexp.MustCompile(`(?i)[A-Z]:\\(?:Program Files(?: \(x86\))?|Windows|AppData|Temp)\\[^\s"'<>|]+`)
	fileURLRe         = regexp.MustCompile(`(?i)file://[^\s"'<>|]+`)

	pemPrivateKeyRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	skKeyRe         = regexp.MustCompile(`\bsk-(?:ant-|proj-|live-|test-)?[A-Za-z0-9_-]{16,}`)
	bearerTokenRe   = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{16,}`)
	githubTokenRe   = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)
	awsAccessKeyRe  = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	slackTokenRe    = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{16,}\b`)
	jwtTokenRe      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)
	inlineSecretKV  = regexp.MustCompile(`(?i)\b((?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|secret(?:[_-]?key)?|client[_-]?secret|private[_-]?key|token|password|passwd|pwd)\s*[:=]\s*)(?:["'][^"'\r\n]{6,}["']|[^\s"'&;,]{6,})`)

	homePathMu     sync.Mutex
	cachedHomeDir  string
	cachedHomeRegs []*regexp.Regexp
)

// blockedAppFragments lists password managers, system security prompts, and Fairy itself.
// Matches against lowercase bundle IDs, executable basenames, and localized app names.
var blockedAppFragments = []string{
	"1password",
	"agilebits.onepassword",
	"bitwarden",
	"keepass",
	"lastpass",
	"dashlane",
	"enpass",
	"com.apple.passwords",
	"keychainaccess",
	"keychain access",
	"钥匙串",
	"securityagent",
	"coreservicesuiagent",
	"localauthentication",
	"loginwindow",
	"credentialuibroker",
	"consent.exe",
	"lockapp",
	"logonui",
	"com.eloxt.fairy",
}

// blockedExactAppNames matches exact lowercase app names to avoid false positives on substrings.
var blockedExactAppNames = map[string]struct{}{
	"passwords": {},
	"密码":        {},
	"fairy":     {},
	"consent":   {},
}

// blockedWindowTitleFragments matches private/incognito browsing windows and auth dialogs.
var blockedWindowTitleFragments = []string{
	"private browsing",
	"inprivate",
	"incognito",
	"private window",
	"无痕",
	"私人浏览",
	"隐私窗口",
	"隐私浏览",
	"私密浏览",
	"1password",
	"bitwarden",
	"keepass",
	"keychain access",
	"钥匙串访问",
}

// sensitiveQueryKeys are stripped from browser URLs before leaving the desktop.
var sensitiveQueryKeys = map[string]struct{}{
	"token":                {},
	"access_token":         {},
	"refresh_token":        {},
	"id_token":             {},
	"code":                 {},
	"secret":               {},
	"key":                  {},
	"api_key":              {},
	"apikey":               {},
	"auth":                 {},
	"authorization":        {},
	"password":             {},
	"passwd":               {},
	"pwd":                  {},
	"sig":                  {},
	"signature":            {},
	"session":              {},
	"session_id":           {},
	"sid":                  {},
	"cookie":               {},
	"jwt":                  {},
	"credential":           {},
	"x-amz-signature":      {},
	"x-amz-credential":     {},
	"x-amz-security-token": {},
}

// IsBlockedAppOrWindow returns true when the foreground application or window belongs
// to the non-bypassable sensitive blocklist (password managers, system auth, private browsing,
// or Fairy itself).
func IsBlockedAppOrWindow(appName, bundleOrExe, windowTitle string) bool {
	appLower := strings.ToLower(strings.TrimSpace(appName))
	bundleLower := strings.ToLower(strings.TrimSpace(bundleOrExe))
	titleLower := strings.ToLower(strings.TrimSpace(windowTitle))

	if _, ok := blockedExactAppNames[appLower]; ok {
		return true
	}
	if _, ok := blockedExactAppNames[strings.TrimSuffix(bundleLower, ".exe")]; ok {
		return true
	}
	for _, frag := range blockedAppFragments {
		if (appLower != "" && strings.Contains(appLower, frag)) ||
			(bundleLower != "" && strings.Contains(bundleLower, frag)) {
			return true
		}
	}
	for _, frag := range blockedWindowTitleFragments {
		if titleLower != "" && strings.Contains(titleLower, frag) {
			return true
		}
	}
	return false
}

func homePathRegexes(home string) []*regexp.Regexp {
	home = strings.TrimRight(strings.TrimSpace(home), `/\`)
	if len(home) <= 1 {
		return nil
	}
	homePathMu.Lock()
	defer homePathMu.Unlock()
	if home == cachedHomeDir && len(cachedHomeRegs) > 0 {
		return cachedHomeRegs
	}
	variants := []string{home}
	if slashHome := strings.ReplaceAll(home, `\`, `/`); slashHome != home {
		variants = append(variants, slashHome)
	}
	regs := make([]*regexp.Regexp, 0, len(variants))
	for _, v := range variants {
		if re, err := regexp.Compile(`(?i)` + regexp.QuoteMeta(v) + `[^\s"'<>|]*`); err == nil {
			regs = append(regs, re)
		}
	}
	cachedHomeDir = home
	cachedHomeRegs = regs
	return regs
}

// RedactHostPaths replaces local filesystem paths, OS usernames embedded in home paths,
// and file:// URLs with a safe placeholder so host paths are never uploaded to the cloud.
func RedactHostPaths(raw string) string {
	if raw == "" {
		return ""
	}
	out := raw
	// Run full-path patterns FIRST so $HOME prefix replacement can never leave trailing path segments behind.
	out = fileURLRe.ReplaceAllString(out, redactedPathToken)
	out = unixHomePathRe.ReplaceAllString(out, redactedPathToken)
	out = unixVarTmpPathRe.ReplaceAllString(out, redactedPathToken)
	out = windowsUserPathRe.ReplaceAllString(out, redactedPathToken)
	out = windowsAnyPathRe.ReplaceAllString(out, redactedPathToken)
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		for _, re := range homePathRegexes(home) {
			out = re.ReplaceAllString(out, redactedPathToken)
		}
	}
	return out
}

// RedactInlineSecrets scrubs common private keys, API keys, bearer tokens, JWTs, and
// inline key=value credentials before ephemeral context leaves the desktop.
func RedactInlineSecrets(raw string) string {
	if raw == "" {
		return ""
	}
	out := pemPrivateKeyRe.ReplaceAllString(raw, redactedSecretToken)
	out = skKeyRe.ReplaceAllString(out, redactedSecretToken)
	out = bearerTokenRe.ReplaceAllString(out, redactedSecretToken)
	out = githubTokenRe.ReplaceAllString(out, redactedSecretToken)
	out = awsAccessKeyRe.ReplaceAllString(out, redactedSecretToken)
	out = slackTokenRe.ReplaceAllString(out, redactedSecretToken)
	out = jwtTokenRe.ReplaceAllString(out, redactedSecretToken)
	out = inlineSecretKV.ReplaceAllString(out, "${1}"+redactedSecretToken)
	return out
}

// SanitizeAppName strips any accidental path prefix/secrets and enforces the protocol rune cap.
func SanitizeAppName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = RedactHostPaths(s)
	s = RedactInlineSecrets(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	return truncateRunes(s, protocol.MaxEphemeralAppNameRunes)
}

// SanitizeWindowTitle redacts local host paths/secrets and enforces the protocol rune cap.
func SanitizeWindowTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = RedactHostPaths(s)
	s = RedactInlineSecrets(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	return truncateRunes(s, protocol.MaxEphemeralWindowTitleRunes)
}

// SanitizeBrowserURL retains only http(s) URLs, strips credentials, fragments, and
// sensitive query parameters, and enforces the protocol rune cap.
func SanitizeBrowserURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if strings.TrimSpace(u.Host) == "" {
		return ""
	}
	u.User = nil
	u.Fragment = ""
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			kl := strings.ToLower(strings.TrimSpace(k))
			if _, drop := sensitiveQueryKeys[kl]; drop ||
				strings.Contains(kl, "token") ||
				strings.Contains(kl, "secret") ||
				strings.Contains(kl, "password") ||
				strings.Contains(kl, "passwd") ||
				strings.Contains(kl, "apikey") ||
				strings.Contains(kl, "api_key") {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	cleaned := RedactInlineSecrets(RedactHostPaths(u.String()))
	return truncateRunes(cleaned, protocol.MaxEphemeralBrowserURLRunes)
}

// TruncateSelectedText normalizes line endings, redacts host paths/secrets, and applies head+tail
// truncation when the selection exceeds MaxEphemeralSelectedTextRunes (4000 runes).
func TruncateSelectedText(raw string) (text string, truncated bool, totalRunes int) {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false, 0
	}
	s = RedactInlineSecrets(RedactHostPaths(s))
	runes := []rune(s)
	totalRunes = len(runes)
	if totalRunes <= protocol.MaxEphemeralSelectedTextRunes {
		return s, false, totalRunes
	}
	markerRunes := []rune(truncatedMiddleMarker)
	budget := protocol.MaxEphemeralSelectedTextRunes - len(markerRunes)
	head := budget / 2
	tail := budget - head
	out := string(runes[:head]) + truncatedMiddleMarker + string(runes[len(runes)-tail:])
	return out, true, totalRunes
}

// SanitizeFrontContext applies the sensitive blocklist and full redaction/truncation pipeline.
func SanitizeFrontContext(in FrontContext) FrontContext {
	if in.Blocked || IsBlockedAppOrWindow(in.AppName, in.BundleID, in.WindowTitle) {
		return FrontContext{
			Blocked:              true,
			AccessibilityGranted: in.AccessibilityGranted,
			PrevHWND:             in.PrevHWND,
		}
	}
	out := FrontContext{
		AppName:              SanitizeAppName(in.AppName),
		BundleID:             strings.TrimSpace(in.BundleID),
		PID:                  in.PID,
		WindowID:             in.WindowID,
		WindowTitle:          SanitizeWindowTitle(in.WindowTitle),
		BrowserURL:           SanitizeBrowserURL(in.BrowserURL),
		PrevHWND:             in.PrevHWND,
		AccessibilityGranted: in.AccessibilityGranted,
	}
	sel, trunc, total := TruncateSelectedText(in.SelectedText)
	out.SelectedText = sel
	out.SelectedTruncated = trunc
	out.SelectedTextRunes = total
	return out
}

// ToEphemeralDTO converts the active, non-dismissed QuickChat chips into the wire DTO.
// Returns nil when no ephemeral context fields remain attached.
// Local-only identifiers (BundleID, PID, WindowID, PrevHWND) are never serialized.
func ToEphemeralDTO(fc FrontContext, includeApp, includeSelected bool, screenshotJPEG []byte) *protocol.EphemeralContextDTO {
	dto := &protocol.EphemeralContextDTO{}
	hasAny := false

	if !fc.Blocked && includeApp {
		if fc.AppName != "" {
			dto.AppName = fc.AppName
			hasAny = true
		}
		if fc.WindowTitle != "" {
			dto.WindowTitle = fc.WindowTitle
			hasAny = true
		}
		if fc.BrowserURL != "" {
			dto.BrowserURL = fc.BrowserURL
			hasAny = true
		}
	}
	if !fc.Blocked && includeSelected && fc.SelectedText != "" {
		dto.SelectedText = fc.SelectedText
		hasAny = true
	}
	if len(screenshotJPEG) > 0 && len(screenshotJPEG) <= protocol.MaxEphemeralScreenshotBytes {
		dto.ScreenshotBase64 = base64.StdEncoding.EncodeToString(screenshotJPEG)
		dto.ScreenshotMimeType = "image/jpeg"
		hasAny = true
	}
	if !hasAny {
		return nil
	}
	return dto
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}
