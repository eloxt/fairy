package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/eloxt/fairy/desktop/model"
)

// activeUILang returns the active resolved UI language ("zh-Hans" or "en").
// When called inside a MyGo reactive scope with a non-nil ShellUI, it subscribes
// to sh.App.ResolvedLang so any language switch immediately re-renders the view.
func activeUILang(sh *ShellUI) string {
	if sh != nil && sh.App != nil && sh.App.ResolvedLang != nil {
		return model.NormalizeResolvedLang(sh.App.ResolvedLang.Get())
	}
	return model.ActiveLang()
}

// peekUILang reads the resolved UI language without creating a reactive subscription.
// Safe for goroutines, event handlers, menu builders, and OS notification dispatch.
func peekUILang(sh *ShellUI) string {
	if sh != nil && sh.App != nil && sh.App.ResolvedLang != nil {
		return model.NormalizeResolvedLang(sh.App.ResolvedLang.Peek())
	}
	return model.ActiveLang()
}

func isEnglishUI(sh *ShellUI) bool {
	return activeUILang(sh) == model.LangEn
}

func isEnglishPeek(sh *ShellUI) bool {
	return peekUILang(sh) == model.LangEn
}

func isEnglishActive() bool {
	return model.ActiveLang() == model.LangEn
}

// tr looks up a localized UI string for the active resolved language without creating
// a reactive subscription on every leaf call (top-level views and dynamic blocks subscribe
// via activeUILang(sh) inside tracked scopes so MyGo reports zero Untracked reads).
func tr(sh *ShellUI, key string) string {
	return trLang(peekUILang(sh), key)
}

// trf formats a localized UI string without creating an untracked subscription.
func trf(sh *ShellUI, key string, args ...any) string {
	return trfLang(peekUILang(sh), key, args...)
}

// trLive looks up a localized UI string and subscribes the current MyGo tracked reactive
// scope (e.g. func() string closures for ui.Text/.Label/.Tooltip/ModalSpec) to ResolvedLang.
func trLive(sh *ShellUI, key string) string {
	return trLang(activeUILang(sh), key)
}

// trfLive formats a localized UI string and subscribes the current MyGo tracked reactive
// scope to ResolvedLang.
func trfLive(sh *ShellUI, key string, args ...any) string {
	return trfLang(activeUILang(sh), key, args...)
}

// trCount formats oneKey when n == 1 and otherKey otherwise without creating an untracked subscription.
func trCount(sh *ShellUI, n int, oneKey, otherKey string, args ...any) string {
	if n == 1 {
		return trf(sh, oneKey, args...)
	}
	return trf(sh, otherKey, args...)
}

// trCountLive formats oneKey when n == 1 and otherKey otherwise inside a tracked reactive scope.
func trCountLive(sh *ShellUI, n int, oneKey, otherKey string, args ...any) string {
	if n == 1 {
		return trfLive(sh, oneKey, args...)
	}
	return trfLive(sh, otherKey, args...)
}

// trCountLang formats oneKey when n == 1 and otherKey otherwise for an explicit resolved language.
func trCountLang(lang string, n int, oneKey, otherKey string, args ...any) string {
	if n == 1 {
		return trfLang(lang, oneKey, args...)
	}
	return trfLang(lang, otherKey, args...)
}

// tUICount formats oneKey when n == 1 and otherKey otherwise using the active language.
func tUICount(n int, oneKey, otherKey string, args ...any) string {
	if n == 1 {
		return tUIf(oneKey, args...)
	}
	return tUIf(otherKey, args...)
}

// trFn returns a reactive ui.StringValue closure subscribing to activeUILang(sh),
// enabling ui.Text, .Label, .Tooltip, and .Placeholder to update live on language
// hot-switch without unmounting surrounding components or losing input focus/state.
func trFn(sh *ShellUI, key string) func() string {
	return func() string {
		return trLang(activeUILang(sh), key)
	}
}

// trfFn returns a reactive formatted ui.StringValue closure subscribing to activeUILang(sh).
func trfFn(sh *ShellUI, key string, args ...any) func() string {
	return func() string {
		return trfLang(activeUILang(sh), key, args...)
	}
}

// trPeek looks up a localized UI string without creating a reactive subscription.
func trPeek(sh *ShellUI, key string) string {
	return trLang(peekUILang(sh), key)
}

// trfPeek formats a localized UI string without creating a reactive subscription.
func trfPeek(sh *ShellUI, key string, args ...any) string {
	return trfLang(peekUILang(sh), key, args...)
}

// tUI looks up a localized UI string using the process-wide active language.
// Intended for pure formatter helpers called inside reactive UI scopes.
func tUI(key string) string {
	return trLang(model.ActiveLang(), key)
}

// tUIf formats a localized UI string using the process-wide active language.
func tUIf(key string, args ...any) string {
	return trfLang(model.ActiveLang(), key, args...)
}

// trLang looks up a UI catalog entry for the specified resolved language.
func trLang(lang, key string) string {
	if v, ok := lookupUIL10n(lang, key); ok {
		return v
	}
	if v, ok := model.LookupModelL10n(lang, key); ok {
		return v
	}
	return key
}

// trfLang formats a UI catalog entry for the specified resolved language.
func trfLang(lang, key string, args ...any) string {
	tpl := trLang(lang, key)
	if len(args) == 0 {
		return tpl
	}
	return fmt.Sprintf(tpl, args...)
}

// lookupUIL10n resolves a key strictly from the desktop UI bilingual catalog.
func lookupUIL10n(lang, key string) (string, bool) {
	if model.NormalizeResolvedLang(lang) == model.LangEn {
		if v, ok := uiCatalogEn[key]; ok {
			return v, true
		}
		if v, ok := uiCatalogZh[key]; ok {
			return v, true
		}
		return "", false
	}
	if v, ok := uiCatalogZh[key]; ok {
		return v, true
	}
	if v, ok := uiCatalogEn[key]; ok {
		return v, true
	}
	return "", false
}

// uiCatalogZhMap returns a defensive copy of the Simplified Chinese UI catalog for tests.
func uiCatalogZhMap() map[string]string {
	out := make(map[string]string, len(uiCatalogZh))
	for k, v := range uiCatalogZh {
		out[k] = v
	}
	return out
}

// uiCatalogEnMap returns a defensive copy of the English UI catalog for tests.
func uiCatalogEnMap() map[string]string {
	out := make(map[string]string, len(uiCatalogEn))
	for k, v := range uiCatalogEn {
		out[k] = v
	}
	return out
}

// languagePrefValues returns the ordered V3.2 Language selector values.
func languagePrefValues() []string {
	return []string{model.UILanguageSystem, model.UILanguageZhCN, model.UILanguageEn}
}

// languagePrefLabel returns the V3.2 Endonym display label for a stored language value:
// 1. system -> 跟随系统 / System
// 2. zh-CN  -> 简体中文 (always Endonym)
// 3. en     -> English  (always Endonym)
func languagePrefLabel(lang, pref string) string {
	switch model.NormalizeUILanguagePref(pref) {
	case model.UILanguageZhCN:
		return trLang(lang, "lang.zh_cn")
	case model.UILanguageEn:
		return trLang(lang, "lang.en")
	default:
		return trLang(lang, "lang.system")
	}
}

// localizeThinkingStatus maps the protocol-compatible DefaultThinkingStatus sentinel
// (or empty string) to the active localized "思考中…" / "Thinking…" copy while
// passing through custom server-emitted <fairy_status> text unchanged.
func localizeThinkingStatus(sh *ShellUI, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == model.DefaultThinkingStatus {
		return trLang(activeUILang(sh), "chat.thinking")
	}
	return trimmed
}

// localizeUIError converts an error into a clean user-facing localized message.
func localizeUIError(sh *ShellUI, err error) string {
	return model.LocalizeError(peekUILang(sh), err)
}

func botColorDisplayName(colorID string) string {
	key := "color." + strings.ToLower(strings.TrimSpace(colorID))
	if v, ok := lookupUIL10n(model.ActiveLang(), key); ok {
		return v
	}
	return tUI("color.graphite")
}

func sceneSymbolDisplayName(iconID string) string {
	key := "symbol." + strings.ToLower(strings.TrimSpace(iconID))
	if v, ok := lookupUIL10n(model.ActiveLang(), key); ok {
		return v
	}
	return tUI("symbol.spark")
}

// localizeUpdateSnapshotMessage returns a live-localized status message for an UpdateSnapshot
// so switching languages updates the About & Updates section immediately even for an already-emitted snapshot.
func localizeUpdateSnapshotMessage(sh *ShellUI, snap UpdateSnapshot) string {
	lang := activeUILang(sh)
	switch snap.Status {
	case UpdateStatusUnconfigured:
		return trLang(lang, "updater.unconfigured")
	case UpdateStatusUpToDate:
		return trLang(lang, "updater.up_to_date")
	case UpdateStatusChecking:
		return trLang(lang, "updater.checking")
	case UpdateStatusAvailable:
		if strings.TrimSpace(snap.AvailableVersion) != "" {
			return trfLang(lang, "updater.available_ver", snap.AvailableVersion)
		}
		return trLang(lang, "updater.available")
	case UpdateStatusMandatoryRequired:
		return trLang(lang, "updater.mandatory_subtitle")
	case UpdateStatusDownloading:
		return trfLang(lang, "updater.downloading_pct", snap.DownloadPercent)
	case UpdateStatusVerifying:
		return trLang(lang, "updater.verifying")
	case UpdateStatusReadyToRelaunch:
		return trLang(lang, "updater.ready_to_relaunch")
	case UpdateStatusVerifyFailed:
		return trLang(lang, "updater.verify_failed")
	case UpdateStatusFallbackFolderOpened:
		return trLang(lang, "updater.fallback_readonly")
	case UpdateStatusCheckFailed:
		if snap.Message == msgUpdateSyncDefer || snap.Message == trLang(model.LangEn, "updater.sync_defer") {
			return trLang(lang, "updater.sync_defer")
		}
		return trLang(lang, "updater.check_failed")
	case UpdateStatusError:
		return trLang(lang, "updater.download_failed")
	default:
		return snap.Message
	}
}

// containsHanRune reports whether s contains any CJK Unified Ideograph rune.
func containsHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// relocalizeCatalogString re-translates a signal-cached UI or model string when the
// active language changes by matching against both zh-Hans and en catalog values of keys.
func relocalizeCatalogString(lang, raw string, keys ...string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	for _, k := range keys {
		if trimmed == trLang(model.LangZhHans, k) || trimmed == trLang(model.LangEn, k) {
			return trLang(lang, k)
		}
	}
	return raw
}

func localizeAuthErrorMessage(lang, raw string) string {
	reloc := relocalizeCatalogString(lang, raw,
		"auth.err_email_pwd_req",
		"auth.err_nickname_req",
		"auth.err_email_req",
		"auth.err_pwd_min",
		"auth.err_pwd_max",
		"auth.err_pwd_mismatch",
		"auth.err_email_code_req",
		"auth.err_new_pwd_min",
		"auth.err_new_pwd_max",
		"auth.err_new_pwd_mismatch",
		"auth.err_bad_credentials",
		"auth.err_bad_current_password",
		"auth.err_network",
		"auth.email_exists_hint",
	)
	if reloc != raw {
		return reloc
	}
	return friendlyAuthErrorLang(raw, lang)
}

func localizeAuthInfoMessage(lang, raw string) string {
	return relocalizeCatalogString(lang, raw,
		"auth.reset_success",
		"auth.register_pending",
		"auth.password_reset_ok",
	)
}

func localizeQuickChatErrorMessage(lang, raw string) string {
	return relocalizeCatalogString(lang, raw,
		"quickchat.err_no_screen_perm",
		"quickchat.err_capture_failed",
		"quickchat.err_no_bot",
	)
}

// approvalDestructiveVerbKey derives the localized confirmation verb key from
// structured tool metadata first, falling back to English keywords and catalog tokens
// without embedding bare CJK literals in logic code.
func approvalDestructiveVerbKey(toolName string, uiMeta map[string]any, title string) string {
	tn := strings.ToLower(strings.TrimSpace(toolName))
	op := ""
	act := ""
	if uiMeta != nil {
		if v, ok := uiMeta["operation_kind"].(string); ok {
			op = strings.ToLower(strings.TrimSpace(v))
		}
		if v, ok := uiMeta["action"].(string); ok {
			act = strings.ToLower(strings.TrimSpace(v))
		}
	}
	for _, token := range []string{tn, op, act} {
		if token == "" {
			continue
		}
		switch {
		case strings.Contains(token, "delete"), strings.Contains(token, "remove"),
			strings.Contains(token, "clear"), strings.Contains(token, "purge"),
			strings.Contains(token, "trash"):
			return "approval.verb_delete"
		case strings.Contains(token, "send"), strings.Contains(token, "mail"):
			return "approval.verb_send"
		}
	}
	t := strings.TrimSpace(title)
	lower := strings.ToLower(t)
	switch {
	case strings.Contains(lower, "delete"), strings.Contains(lower, "remove"), strings.Contains(lower, "clear"),
		strings.Contains(t, trLang(model.LangZhHans, "common.delete")),
		strings.Contains(t, trLang(model.LangZhHans, "common.remove")),
		strings.Contains(t, trLang(model.LangZhHans, "common.clear")):
		return "approval.verb_delete"
	case strings.Contains(lower, "send"),
		strings.Contains(t, trLang(model.LangZhHans, "composer.send")):
		return "approval.verb_send"
	default:
		return "approval.verb_confirm"
	}
}

// localizeMemoryPanelWarning normalizes memory save warnings into the active UI language
// using structured catalog entries and English tokens with zero bare CJK literals.
func localizeMemoryPanelWarning(lang, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	zhSep := trLang(model.LangZhHans, "memory.warn_sep")
	normalized := strings.ReplaceAll(raw, zhSep, ";")
	parts := strings.Split(normalized, ";")
	zhRedacted := model.TrLang(model.LangZhHans, "mem.warn_redacted_secrets")
	enRedacted := model.TrLang(model.LangEn, "mem.warn_redacted_secrets")
	zhTooLong := model.TrLang(model.LangZhHans, "mem.warn_too_long")
	enTooLong := model.TrLang(model.LangEn, "mem.warn_too_long")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		lower := strings.ToLower(p)
		switch {
		case p == zhRedacted || p == enRedacted ||
			strings.Contains(p, zhRedacted) ||
			strings.Contains(lower, "redact") || strings.Contains(lower, "secret") || strings.Contains(lower, "password"):
			out = append(out, trLang(lang, "memory.warn_redacted"))
		case p == zhTooLong || p == enTooLong ||
			strings.Contains(p, zhTooLong) ||
			strings.Contains(p, "400") || strings.Contains(lower, "split") || strings.Contains(lower, "too long"):
			out = append(out, trLang(lang, "memory.warn_split"))
		default:
			out = append(out, p)
		}
	}
	return strings.Join(out, trLang(lang, "memory.warn_sep"))
}

// localizeSidebarPreview dynamically re-localizes cached attachment preview prefixes
// (e.g. "[图片]" / "[Image]", "[文档] foo.pdf" / "[Document] foo.pdf", "[图片 ×2]", "[附件 ×3]")
// when the user hot-switches UI language without requiring a resync from SQLite/server.
func localizeSidebarPreview(lang, preview string) string {
	trimmed := strings.TrimSpace(preview)
	if trimmed == "" {
		return preview
	}
	// 1. Exact or prefix single-image marker: "[图片]" <-> "[Image]"
	zhImg := model.TrLang(model.LangZhHans, "att.preview_image_one")
	enImg := model.TrLang(model.LangEn, "att.preview_image_one")
	dstImg := model.TrLang(lang, "att.preview_image_one")
	for _, src := range []string{zhImg, enImg} {
		if trimmed == src {
			return dstImg
		}
		if strings.HasPrefix(trimmed, src+" ") {
			return dstImg + trimmed[len(src):]
		}
	}
	// 2. Single-document prefix: "[文档] " <-> "[Document] "
	zhDocPfx := strings.TrimSuffix(model.TrLang(model.LangZhHans, "att.preview_doc_one"), "%s")
	enDocPfx := strings.TrimSuffix(model.TrLang(model.LangEn, "att.preview_doc_one"), "%s")
	dstDocPfx := strings.TrimSuffix(model.TrLang(lang, "att.preview_doc_one"), "%s")
	for _, src := range []string{zhDocPfx, enDocPfx} {
		if src != "" && strings.HasPrefix(trimmed, src) {
			return dstDocPfx + trimmed[len(src):]
		}
	}
	// 3. Multi-image / multi-attachment prefixes: "[图片 ×N]" / "[附件 ×N]"
	for _, key := range []string{"att.preview_image_many", "att.preview_many"} {
		zhTmpl := model.TrLang(model.LangZhHans, key)
		enTmpl := model.TrLang(model.LangEn, key)
		dstTmpl := model.TrLang(lang, key)
		for _, tmpl := range []string{zhTmpl, enTmpl} {
			idx := strings.Index(tmpl, "%d")
			if idx < 0 {
				continue
			}
			pfx := tmpl[:idx]
			sfx := tmpl[idx+2:]
			if !strings.HasPrefix(trimmed, pfx) {
				continue
			}
			rest := trimmed[len(pfx):]
			endIdx := strings.Index(rest, sfx)
			if endIdx <= 0 {
				continue
			}
			numStr := rest[:endIdx]
			n, err := strconv.Atoi(numStr)
			if err != nil {
				continue
			}
			after := rest[endIdx+len(sfx):]
			return fmt.Sprintf(dstTmpl, n) + after
		}
	}
	return preview
}
