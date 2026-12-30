package clienttools

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
)

const (
	// LangZhHans is the canonical Simplified Chinese locale tag.
	LangZhHans = "zh-Hans"
	// LangEn is the canonical English locale tag.
	LangEn = "en"
)

var activeLangVal atomic.Value

func init() {
	activeLangVal.Store(LangZhHans)
}

// NormalizeLang normalizes any locale tag to "zh-Hans" or "en".
func NormalizeLang(lang string) string {
	low := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(lang), "_", "-"))
	if low == "en" || strings.HasPrefix(low, "en-") {
		return LangEn
	}
	return LangZhHans
}

// SetActiveLang sets the process-wide active language for clienttools ("zh-Hans" or "en").
// Called automatically by desktop/model.SetActiveLang whenever the desktop language changes.
func SetActiveLang(lang string) {
	activeLangVal.Store(NormalizeLang(lang))
}

// ActiveLang returns the current process-wide active language ("zh-Hans" or "en").
func ActiveLang() string {
	if v, ok := activeLangVal.Load().(string); ok && v == LangEn {
		return LangEn
	}
	return LangZhHans
}

// TrLang looks up key in the clienttools bilingual catalog for lang ("zh-Hans" or "en").
func TrLang(lang, key string) string {
	if NormalizeLang(lang) == LangEn {
		if v, ok := ctCatalogEn[key]; ok {
			return v
		}
	}
	if v, ok := ctCatalogZh[key]; ok {
		return v
	}
	if v, ok := ctCatalogEn[key]; ok {
		return v
	}
	return key
}

// TrfLang formats a localized catalog entry for lang.
func TrfLang(lang, key string, args ...any) string {
	return fmt.Sprintf(TrLang(lang, key), args...)
}

// ctT looks up key for the currently active desktop language.
func ctT(key string) string {
	return TrLang(ActiveLang(), key)
}

// ctTf formats key for the currently active desktop language.
func ctTf(key string, args ...any) string {
	return fmt.Sprintf(ctT(key), args...)
}

// CatalogKeys returns shallow copies of the zh and en catalogs for test verification.
func CatalogKeys() (zh, en map[string]string) {
	zh = make(map[string]string, len(ctCatalogZh))
	for k, v := range ctCatalogZh {
		zh[k] = v
	}
	en = make(map[string]string, len(ctCatalogEn))
	for k, v := range ctCatalogEn {
		en[k] = v
	}
	return zh, en
}

// MacOSScreenPermissionRestartHintText returns the localized soft restart hint for macOS Screen Recording.
func MacOSScreenPermissionRestartHintText() string {
	return ctT("ct.screen.restart_hint")
}

// localizedSentinelError preserves errors.Is identity while rendering Error() in the active language.
type localizedSentinelError struct {
	key string
}

func (e *localizedSentinelError) Error() string {
	return ctT(e.key)
}

type wrappedLocalizedError struct {
	msg string
	err error
}

func (e *wrappedLocalizedError) Error() string { return e.msg }
func (e *wrappedLocalizedError) Unwrap() error { return e.err }

func ctWrapErr(key string, err error) error {
	if err == nil {
		return errors.New(ctT(key))
	}
	return &wrappedLocalizedError{msg: ctTf(key, err), err: err}
}

func ctPlural(keyOne, keyOther string, n int) string {
	if n == 1 {
		return ctTf(keyOne, n)
	}
	return ctTf(keyOther, n)
}
