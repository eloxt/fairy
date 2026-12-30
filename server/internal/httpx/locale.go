package httpx

import (
	"context"
	"net/http"

	"github.com/eloxt/fairy/shared/protocol"
)

type localeContextKey struct{}

// WithLocale returns a derived context carrying the canonical request locale ("zh-CN" or "en").
func WithLocale(ctx context.Context, locale string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, localeContextKey{}, protocol.ResolveLocale(locale))
}

// LocaleFromContext extracts the effective locale from ctx, defaulting to "zh-CN"
// for backward compatibility with legacy clients and tests.
func LocaleFromContext(ctx context.Context) string {
	if ctx != nil {
		if v, ok := ctx.Value(localeContextKey{}).(string); ok && v != "" {
			return protocol.ResolveLocale(v)
		}
	}
	return protocol.DefaultLocale
}

// HasLocaleInContext reports whether a locale has been explicitly attached to ctx.
func HasLocaleInContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(localeContextKey{}).(string)
	return ok && v != ""
}

// RequestContextWithLocale returns r.Context() with Accept-Language parsed and attached
// if not already injected by LocaleMiddleware and an explicit supported/valid language is present.
func RequestContextWithLocale(r *http.Request) context.Context {
	if r == nil {
		return context.Background()
	}
	if HasLocaleInContext(r.Context()) {
		return r.Context()
	}
	if loc := protocol.ParseAcceptLanguageOptional(r.Header.Get(protocol.HeaderAcceptLanguage)); loc != "" {
		return WithLocale(r.Context(), loc)
	}
	return r.Context()
}

// IsEnglish reports whether ctx resolves to English ("en").
func IsEnglish(ctx context.Context) bool {
	return LocaleFromContext(ctx) == protocol.LocaleEn
}

// LocaleText returns en when ctx resolves to English, or zh otherwise.
func LocaleText(ctx context.Context, zh, en string) string {
	if IsEnglish(ctx) {
		return en
	}
	return zh
}

// LocaleMiddleware parses the Accept-Language header on HTTP and WebSocket upgrade requests
// and attaches the resolved canonical locale ("zh-CN" or "en") to the request context only
// when an explicit usable language range is present.
func LocaleMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loc := protocol.ParseAcceptLanguageOptional(r.Header.Get(protocol.HeaderAcceptLanguage)); loc != "" {
			r = r.WithContext(WithLocale(r.Context(), loc))
		}
		next.ServeHTTP(w, r)
	})
}
