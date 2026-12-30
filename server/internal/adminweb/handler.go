package adminweb

import (
	"bytes"
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
)

//go:embed all:dist
var embeddedDist embed.FS

const (
	cspHeaderValue = "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; object-src 'none'"
)

// ApplySecurityHeaders enforces the four mandatory security headers for /admin responses.
func ApplySecurityHeaders(h http.Header) {
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", cspHeaderValue)
}

// ProtectAdminPrefix wraps the application handler (outside CORS and ServeMux) so every request
// targeting /admin or /admin/* (including pre-clean paths like //admin/, /foo/../admin/, or
// RFC 9112 absolute-form URLs) receives the four mandatory security headers (including 405, 404,
// and OPTIONS preflight) and suspicious paths are rejected with 404 + no-store before ServeMux
// path cleaning can emit a 301/307 redirect.
func ProtectAdminPrefix(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPath := requestRawPath(r)
		candidates := []string{r.URL.Path, r.URL.RawPath, r.URL.EscapedPath(), rawPath}
		if targetsAdminScope(candidates...) {
			ApplySecurityHeaders(w.Header())
			if hasSuspiciousPath(candidates...) {
				writeNotFound(w)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isAdminScopePath(p string) bool {
	return p == "/admin" || strings.HasPrefix(p, "/admin/")
}

func targetsAdminScope(candidates ...string) bool {
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if isAdminScopePath(c) {
			return true
		}
		if strings.HasPrefix(c, "/") && isAdminScopePath(path.Clean(c)) {
			return true
		}
		if unescaped, err := url.PathUnescape(c); err == nil && unescaped != c {
			if isAdminScopePath(unescaped) {
				return true
			}
			if strings.HasPrefix(unescaped, "/") && isAdminScopePath(path.Clean(unescaped)) {
				return true
			}
		}
	}
	return false
}

func isValidScheme(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		isAlpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		isDigit := ch >= '0' && ch <= '9'
		if i == 0 {
			if !isAlpha {
				return false
			}
			continue
		}
		if !isAlpha && !isDigit && ch != '+' && ch != '-' && ch != '.' {
			return false
		}
	}
	return true
}

func requestRawPath(r *http.Request) string {
	if r == nil {
		return ""
	}
	if r.RequestURI != "" {
		raw := r.RequestURI
		if idx := strings.IndexByte(raw, '?'); idx >= 0 {
			raw = raw[:idx]
		}
		// RFC 9112 absolute-form (e.g. "HTTPS://fairy.eloxt.cn/admin/"): strip scheme+authority
		// before inspecting path segments so "https://" does not falsely trigger "//" detection.
		if schemeIdx := strings.Index(raw, "://"); schemeIdx > 0 && isValidScheme(raw[:schemeIdx]) {
			rest := raw[schemeIdx+3:]
			if slashIdx := strings.IndexByte(rest, '/'); slashIdx >= 0 {
				raw = rest[slashIdx:]
			} else {
				raw = "/"
			}
		}
		return raw
	}
	if r.URL != nil {
		if r.URL.RawPath != "" {
			return r.URL.RawPath
		}
		return r.URL.Path
	}
	return ""
}

// RedirectToAdminRoot redirects GET/HEAD /admin to /admin/ with security headers applied,
// and rejects non-GET/HEAD methods with 405 Method Not Allowed.
func RedirectToAdminRoot(w http.ResponseWriter, r *http.Request) {
	ApplySecurityHeaders(w.Header())
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	http.Redirect(w, r, "/admin/", http.StatusFound)
}

// NewHandler returns an http.Handler serving the embedded /admin SPA bundle.
func NewHandler() http.Handler {
	sub, err := fs.Sub(embeddedDist, "dist")
	if err != nil {
		return NewHandlerFromFS(nil)
	}
	return NewHandlerFromFS(sub)
}

// NewHandlerFromFS returns an http.Handler serving the /admin SPA from the provided fs.FS.
func NewHandlerFromFS(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ApplySecurityHeaders(w.Header())

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		if r.URL.Path == "/admin" {
			http.Redirect(w, r, "/admin/", http.StatusFound)
			return
		}

		if hasSuspiciousPath(r.URL.Path, r.URL.RawPath, r.URL.EscapedPath(), requestRawPath(r)) {
			writeNotFound(w)
			return
		}

		if !strings.HasPrefix(r.URL.Path, "/admin/") {
			writeNotFound(w)
			return
		}

		rel := strings.TrimPrefix(r.URL.Path, "/admin/")
		rel = strings.TrimSuffix(rel, "/")

		if rel == "" || rel == "index.html" {
			serveIndexHTML(w, r, fsys)
			return
		}

		if hasHiddenSegment(rel) || !fs.ValidPath(rel) {
			writeNotFound(w)
			return
		}

		if fsys != nil {
			if info, err := fs.Stat(fsys, rel); err == nil && !info.IsDir() {
				data, readErr := fs.ReadFile(fsys, rel)
				if readErr != nil {
					writeNotFound(w)
					return
				}
				if strings.HasPrefix(rel, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "public, max-age=3600")
				}
				if ct := contentTypeForPath(rel); ct != "" {
					w.Header().Set("Content-Type", ct)
				}
				http.ServeContent(w, r, info.Name(), info.ModTime(), bytes.NewReader(data))
				return
			}
		}

		// Missing file with an extension in the final segment must 404 rather than returning HTML.
		base := path.Base(rel)
		if path.Ext(base) != "" {
			writeNotFound(w)
			return
		}

		// Extensionless SPA route falls back to index.html.
		serveIndexHTML(w, r, fsys)
	})
}

func serveIndexHTML(w http.ResponseWriter, r *http.Request, fsys fs.FS) {
	w.Header().Set("Cache-Control", "no-store")
	if fsys == nil {
		writeBundleUnavailable(w)
		return
	}
	info, err := fs.Stat(fsys, "index.html")
	if err != nil || info.IsDir() {
		writeBundleUnavailable(w)
		return
	}
	data, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		writeBundleUnavailable(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", info.ModTime(), bytes.NewReader(data))
}

func writeNotFound(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "not found", http.StatusNotFound)
}

func writeBundleUnavailable(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte("Fairy Admin Web UI bundle is not built into this binary.\n"))
}

func hasSuspiciousPath(candidates ...string) bool {
	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		lower := strings.ToLower(raw)
		if strings.ContainsRune(raw, '\x00') ||
			strings.Contains(lower, "%00") ||
			strings.ContainsRune(raw, '\\') ||
			strings.Contains(raw, "//") ||
			strings.Contains(lower, "%2f%2f") ||
			strings.Contains(lower, "%5c") ||
			strings.Contains(lower, "%2e%2e") ||
			strings.Contains(lower, "..") {
			return true
		}
	}
	return false
}

func hasHiddenSegment(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func contentTypeForPath(rel string) string {
	ext := strings.ToLower(path.Ext(rel))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".ico":
		return "image/x-icon"
	case ".woff2":
		return "font/woff2"
	case ".map":
		return "application/json; charset=utf-8"
	default:
		return mime.TypeByExtension(ext)
	}
}
