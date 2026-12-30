package model

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// UILanguageSystem follows the host OS preferred language (default).
	UILanguageSystem = "system"
	// UILanguageZhCN forces Simplified Chinese UI.
	UILanguageZhCN = "zh-CN"
	// UILanguageEn forces English UI.
	UILanguageEn = "en"

	// LangZhHans is the resolved internal locale tag for Simplified Chinese (matches MyGo locales/zh-Hans).
	LangZhHans = "zh-Hans"
	// LangEn is the resolved internal locale tag for English.
	LangEn = "en"
)

var (
	l10nMu             sync.RWMutex
	activeLang         = LangZhHans
	osLocaleOverride   string
	preferredLangsFunc func() []string
)

// RegisterOSPreferredLanguagesFunc registers a hook (typically wired from desktop/main.go
// to mygo.App.PreferredLanguages) used when resolving "system" UI language.
func RegisterOSPreferredLanguagesFunc(fn func() []string) {
	l10nMu.Lock()
	preferredLangsFunc = fn
	l10nMu.Unlock()
}

// SetOSLocaleOverride overrides OS locale detection for deterministic tests.
// Pass "" to restore live OS detection.
func SetOSLocaleOverride(locale string) {
	l10nMu.Lock()
	osLocaleOverride = strings.TrimSpace(locale)
	l10nMu.Unlock()
}

// OSLocaleOverride returns the current test override, if any.
func OSLocaleOverride() string {
	l10nMu.RLock()
	v := osLocaleOverride
	l10nMu.RUnlock()
	return v
}

// DetectOSLocale detects the host OS preferred language tag.
// Priority: test override > registered platform preferred languages > POSIX env vars > "en".
func DetectOSLocale() string {
	l10nMu.RLock()
	override := osLocaleOverride
	prefFn := preferredLangsFunc
	l10nMu.RUnlock()

	if override != "" {
		return override
	}
	if prefFn != nil {
		for _, tag := range prefFn() {
			if norm := firstValidLocaleTag(tag); norm != "" {
				return norm
			}
		}
	}
	for _, key := range []string{"LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		for _, part := range strings.Split(raw, ":") {
			if norm := firstValidLocaleTag(part); norm != "" {
				return norm
			}
		}
	}
	return LangEn
}

func firstValidLocaleTag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Support comma-separated lists like "en-US,zh-CN".
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if idx := strings.IndexAny(item, ".@;"); idx >= 0 {
			item = strings.TrimSpace(item[:idx])
		}
		low := strings.ToLower(item)
		if low == "" || low == "c" || low == "posix" || low == "und" || low == "*" {
			continue
		}
		return strings.ReplaceAll(item, "_", "-")
	}
	return ""
}

// NormalizeUILanguagePref normalizes a stored UI language preference into
// one of "system", "zh-CN", or "en".
func NormalizeUILanguagePref(pref string) string {
	s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(pref), "_", "-"))
	switch {
	case s == "" || s == "system" || s == "auto":
		return UILanguageSystem
	case s == "zh" || strings.HasPrefix(s, "zh-"):
		return UILanguageZhCN
	case s == "en" || strings.HasPrefix(s, "en-"):
		return UILanguageEn
	default:
		return UILanguageSystem
	}
}

// ResolveUILanguage resolves a preference ("system" | "zh-CN" | "en") and an OS locale tag
// into the canonical desktop resolved locale ("zh-Hans" or "en").
//   - "zh-CN" (or any zh* pref) -> "zh-Hans"
//   - "en" (or any en* pref) -> "en"
//   - "system" / unknown -> inspects osLocale (zh* -> "zh-Hans", all others -> "en")
func ResolveUILanguage(pref string, osLocale string) string {
	switch NormalizeUILanguagePref(pref) {
	case UILanguageZhCN:
		return LangZhHans
	case UILanguageEn:
		return LangEn
	}
	tag := firstValidLocaleTag(osLocale)
	low := strings.ToLower(tag)
	if low == "zh" || strings.HasPrefix(low, "zh-") {
		return LangZhHans
	}
	return LangEn
}

// AcceptLanguageHeader maps a resolved locale ("zh-Hans" / "en") or preference to the
// HTTP Accept-Language header value expected by Fairy Server ("zh-CN" or "en").
func AcceptLanguageHeader(resolvedLang string) string {
	low := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(resolvedLang), "_", "-"))
	if low == "zh" || strings.HasPrefix(low, "zh-") {
		return protocol.LocaleZhCN
	}
	return protocol.LocaleEn
}

// NormalizeResolvedLang normalizes a locale string into "zh-Hans" or "en",
// falling back to ActiveLang() when empty.
func NormalizeResolvedLang(lang string) string {
	s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(lang), "_", "-"))
	if s == "" {
		return ActiveLang()
	}
	if s == "zh" || strings.HasPrefix(s, "zh-") {
		return LangZhHans
	}
	return LangEn
}

// ActiveLang returns the current process-wide active desktop UI language ("zh-Hans" or "en").
func ActiveLang() string {
	l10nMu.RLock()
	v := activeLang
	l10nMu.RUnlock()
	if v == LangEn {
		return LangEn
	}
	return LangZhHans
}

// SetActiveLang sets the process-wide active desktop UI language ("zh-Hans" or "en").
func SetActiveLang(lang string) {
	norm := LangEn
	low := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(lang), "_", "-"))
	if low == "zh" || strings.HasPrefix(low, "zh-") {
		norm = LangZhHans
	}
	l10nMu.Lock()
	activeLang = norm
	l10nMu.Unlock()
	clienttools.SetActiveLang(norm)
}

// IsEnglish reports whether the active language is English.
func IsEnglish() bool {
	return ActiveLang() == LangEn
}

// IsEnglishLang reports whether lang resolves to English.
func IsEnglishLang(lang string) bool {
	return NormalizeResolvedLang(lang) == LangEn
}

// TrLang looks up key in the model bilingual catalog for lang ("zh-Hans" or "en").
// Fallback chain: target lang -> English -> Simplified Chinese -> key.
func TrLang(lang, key string) string {
	norm := NormalizeResolvedLang(lang)
	if norm == LangEn {
		if v, ok := modelCatalogEn[key]; ok {
			return v
		}
		if v, ok := modelCatalogZh[key]; ok {
			return v
		}
		return key
	}
	if v, ok := modelCatalogZh[key]; ok {
		return v
	}
	if v, ok := modelCatalogEn[key]; ok {
		return v
	}
	return key
}

// TrfLang formats a localized catalog template with fmt.Sprintf.
func TrfLang(lang, key string, args ...any) string {
	tmpl := TrLang(lang, key)
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}

// T looks up key in the model catalog for ActiveLang().
func T(key string) string {
	return TrLang(ActiveLang(), key)
}

// Tf formats key in the model catalog for ActiveLang().
func Tf(key string, args ...any) string {
	return TrfLang(ActiveLang(), key, args...)
}

// TCount formats oneKey when n == 1 and otherKey otherwise using ActiveLang().
func TCount(n int, oneKey, otherKey string, args ...any) string {
	if n == 1 {
		return Tf(oneKey, args...)
	}
	return Tf(otherKey, args...)
}

// LookupModelL10n returns the localized string and whether the key exists in the model catalog.
func LookupModelL10n(lang, key string) (string, bool) {
	norm := NormalizeResolvedLang(lang)
	if norm == LangEn {
		if v, ok := modelCatalogEn[key]; ok {
			return v, true
		}
		if v, ok := modelCatalogZh[key]; ok {
			return v, true
		}
		return "", false
	}
	if v, ok := modelCatalogZh[key]; ok {
		return v, true
	}
	if v, ok := modelCatalogEn[key]; ok {
		return v, true
	}
	return "", false
}

// ModelCatalogZh returns a shallow copy of the Simplified Chinese model catalog for validation tests.
func ModelCatalogZh() map[string]string {
	out := make(map[string]string, len(modelCatalogZh))
	for k, v := range modelCatalogZh {
		out[k] = v
	}
	return out
}

// ModelCatalogEn returns a shallow copy of the English model catalog for validation tests.
func ModelCatalogEn() map[string]string {
	out := make(map[string]string, len(modelCatalogEn))
	for k, v := range modelCatalogEn {
		out[k] = v
	}
	return out
}

// AllProtocolErrorCodes lists all 20 canonical protocol.ErrorCode values for completeness validation.
var AllProtocolErrorCodes = []protocol.ErrorCode{
	protocol.ErrBadRequest,
	protocol.ErrValidation,
	protocol.ErrUnauthorized,
	protocol.ErrForbidden,
	protocol.ErrNotFound,
	protocol.ErrConflict,
	protocol.ErrRateLimited,
	protocol.ErrInternal,
	protocol.ErrAccountPending,
	protocol.ErrAccountDisabled,
	protocol.ErrAccountRejected,
	protocol.ErrInvalidCredentials,
	protocol.ErrEmailExists,
	protocol.ErrInvalidResetCode,
	protocol.ErrModelDisabled,
	protocol.ErrVisionNotSupported,
	protocol.ErrBotBusy,
	protocol.ErrDefaultBotProtected,
	protocol.ErrMemoryBudgetExceeded,
	protocol.ErrOAuthConfigRequired,
}

func errorCodeCatalogKey(code protocol.ErrorCode) (string, bool) {
	switch code {
	case protocol.ErrBadRequest:
		return "err.code.ERR_BAD_REQUEST", true
	case protocol.ErrValidation:
		return "err.code.ERR_VALIDATION", true
	case protocol.ErrUnauthorized:
		return "err.code.ERR_UNAUTHORIZED", true
	case protocol.ErrForbidden:
		return "err.code.ERR_FORBIDDEN", true
	case protocol.ErrNotFound:
		return "err.code.ERR_NOT_FOUND", true
	case protocol.ErrConflict:
		return "err.code.ERR_CONFLICT", true
	case protocol.ErrRateLimited:
		return "err.code.ERR_RATE_LIMITED", true
	case protocol.ErrInternal:
		return "err.code.ERR_INTERNAL", true
	case protocol.ErrAccountPending:
		return "err.code.ERR_ACCOUNT_PENDING", true
	case protocol.ErrAccountDisabled:
		return "err.code.ERR_ACCOUNT_DISABLED", true
	case protocol.ErrAccountRejected:
		return "err.code.ERR_ACCOUNT_REJECTED", true
	case protocol.ErrInvalidCredentials:
		return "err.code.ERR_INVALID_CREDENTIALS", true
	case protocol.ErrEmailExists:
		return "err.code.ERR_EMAIL_EXISTS", true
	case protocol.ErrInvalidResetCode:
		return "err.code.ERR_INVALID_RESET_CODE", true
	case protocol.ErrModelDisabled:
		return "err.code.ERR_MODEL_DISABLED", true
	case protocol.ErrVisionNotSupported:
		return "err.code.ERR_VISION_NOT_SUPPORTED", true
	case protocol.ErrBotBusy:
		return "err.code.ERR_BOT_BUSY", true
	case protocol.ErrDefaultBotProtected:
		return "err.code.ERR_DEFAULT_BOT_PROTECTED", true
	case protocol.ErrMemoryBudgetExceeded:
		return "err.code.ERR_MEMORY_BUDGET_EXCEEDED", true
	case protocol.ErrOAuthConfigRequired:
		return "err.code.ERR_OAUTH_CONFIG_REQUIRED", true
	default:
		return "", false
	}
}

func stripErrCodePrefix(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "ERR_") {
		if idx := strings.IndexByte(s, ':'); idx > 0 && idx < 48 {
			return strings.TrimSpace(s[idx+1:])
		}
	}
	return s
}

func messageMatchesLanguage(lang, msg string) bool {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return false
	}
	hasHan := containsCJK(msg)
	if IsEnglishLang(lang) {
		return !hasHan
	}
	return hasHan
}

// LocalizeAPIError maps all 20 protocol.ErrorCode values (and HTTP status fallbacks) into
// localized user-facing text for lang ("zh-Hans" or "en"), preventing raw server Chinese
// from leaking into English UI or raw technical English from leaking into Chinese UI.
func LocalizeAPIError(lang string, code protocol.ErrorCode, httpStatus int, rawMessage string) string {
	norm := NormalizeResolvedLang(lang)
	clean := stripErrCodePrefix(rawMessage)

	switch code {
	// 16 codes (including ERR_INTERNAL) strictly mapped via client bilingual catalog so raw
	// backend technical errors (e.g. "pq: deadlock detected") never leak into user-facing UI.
	case protocol.ErrInternal,
		protocol.ErrUnauthorized,
		protocol.ErrAccountPending,
		protocol.ErrAccountDisabled,
		protocol.ErrAccountRejected,
		protocol.ErrInvalidCredentials,
		protocol.ErrEmailExists,
		protocol.ErrInvalidResetCode,
		protocol.ErrModelDisabled,
		protocol.ErrVisionNotSupported,
		protocol.ErrBotBusy,
		protocol.ErrDefaultBotProtected,
		protocol.ErrMemoryBudgetExceeded,
		protocol.ErrOAuthConfigRequired,
		protocol.ErrRateLimited,
		protocol.ErrNotFound:
		if key, ok := errorCodeCatalogKey(code); ok {
			return TrLang(norm, key)
		}
	// 4 detail-bearing codes: prefer server reason only when it matches target language
	case protocol.ErrValidation,
		protocol.ErrConflict,
		protocol.ErrForbidden,
		protocol.ErrBadRequest:
		if messageMatchesLanguage(norm, clean) {
			return clean
		}
		if key, ok := errorCodeCatalogKey(code); ok {
			return TrLang(norm, key)
		}
	}

	if messageMatchesLanguage(norm, clean) {
		return clean
	}

	switch httpStatus {
	case http.StatusUnauthorized:
		return TrLang(norm, "err.code.ERR_UNAUTHORIZED")
	case http.StatusForbidden:
		return TrLang(norm, "err.code.ERR_FORBIDDEN")
	case http.StatusNotFound:
		return TrLang(norm, "err.code.ERR_NOT_FOUND")
	case http.StatusConflict:
		return TrLang(norm, "err.code.ERR_CONFLICT")
	case http.StatusTooManyRequests:
		return TrLang(norm, "err.code.ERR_RATE_LIMITED")
	case http.StatusBadRequest:
		return TrLang(norm, "err.code.ERR_BAD_REQUEST")
	}
	if httpStatus >= 500 {
		return TrLang(norm, "err.code.ERR_INTERNAL")
	}
	return TrLang(norm, "err.request_failed")
}

// LocalizeError formats any error (including *APIError, network errors, timeouts)
// into user-facing text for lang ("zh-Hans" or "en").
func LocalizeError(lang string, err error) string {
	if err == nil {
		return ""
	}
	norm := NormalizeResolvedLang(lang)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		return LocalizeAPIError(norm, apiErr.Code, apiErr.StatusCode, apiErr.Message)
	}
	var pErr *protocol.APIError
	if errors.As(err, &pErr) && pErr != nil {
		return LocalizeAPIError(norm, pErr.Code, 0, pErr.Message)
	}
	raw := stripErrCodePrefix(err.Error())
	low := strings.ToLower(raw)
	switch {
	case strings.Contains(low, "connection refused") || strings.Contains(low, "no such host") ||
		strings.Contains(low, "network is unreachable") || strings.Contains(low, "dial tcp") ||
		strings.Contains(low, "eof"):
		return TrLang(norm, "err.network_unreachable")
	case strings.Contains(low, "context deadline exceeded") || strings.Contains(low, "timeout") || strings.Contains(low, "timed out"):
		return TrLang(norm, "err.network_timeout")
	case strings.Contains(low, "context canceled"):
		return TrLang(norm, "err.request_canceled")
	}
	if messageMatchesLanguage(norm, raw) {
		return raw
	}
	return TrLang(norm, "err.request_failed")
}
