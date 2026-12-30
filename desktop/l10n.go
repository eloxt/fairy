package main

import (
	"fmt"
	"strings"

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
