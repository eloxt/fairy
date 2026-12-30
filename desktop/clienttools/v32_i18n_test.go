package clienttools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV32_R2_P0_3_ClientToolsCatalogParityAndEnglish(t *testing.T) {
	prev := ActiveLang()
	t.Cleanup(func() { SetActiveLang(prev) })

	zh, en := CatalogKeys()
	if len(zh) == 0 || len(en) == 0 {
		t.Fatalf("clienttools catalogs must not be empty: zh=%d en=%d", len(zh), len(en))
	}
	hanRe := regexp.MustCompile(`[\x{4e00}-\x{9fff}]`)
	verbRe := regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*(?:\*|\d+)?(?:\.(?:\*|\d+))?[vTtbcdoqxXUeEfFgGsp%]`)
	extractVerbs := func(s string) []string {
		var out []string
		for _, m := range verbRe.FindAllString(s, -1) {
			if m != "%%" {
				out = append(out, m)
			}
		}
		return out
	}

	for k, zv := range zh {
		if strings.TrimSpace(zv) == "" {
			t.Errorf("ctCatalogZh[%q] is empty", k)
		}
		ev, ok := en[k]
		if !ok {
			t.Errorf("key %q missing in ctCatalogEn", k)
			continue
		}
		if strings.TrimSpace(ev) == "" {
			t.Errorf("ctCatalogEn[%q] is empty", k)
		}
		if hanRe.MatchString(ev) {
			t.Errorf("ctCatalogEn[%q] leaked Han characters: %q", k, ev)
		}
		if strings.Join(extractVerbs(zv), ",") != strings.Join(extractVerbs(ev), ",") {
			t.Errorf("clienttools placeholder mismatch for %q: zh=%q en=%q", k, zv, ev)
		}
	}
	for k := range en {
		if _, ok := zh[k]; !ok {
			t.Errorf("key %q exists in ctCatalogEn but missing in ctCatalogZh", k)
		}
	}

	// Verify localized sentinels preserve errors.Is in both languages and produce zero Han in English.
	sentinels := []error{
		ErrUnsafeURLScheme,
		ErrNoAuthorizedDirs,
		ErrOutsideAuthorizedDir,
		ErrSensitiveFileBlocked,
		ErrAppNotFound,
	}
	SetActiveLang(LangEn)
	for _, err := range sentinels {
		wrapped := ctWrapErr("ct.open.err_not_found", err)
		if !errors.Is(wrapped, err) {
			t.Errorf("errors.Is failed for localized sentinel %v", err)
		}
		if hanRe.MatchString(err.Error()) {
			t.Errorf("sentinel %q leaked Han in English: %q", err, err.Error())
		}
	}
	if hint := MacOSScreenPermissionRestartHintText(); hint == "" || hanRe.MatchString(hint) {
		t.Fatalf("MacOSScreenPermissionRestartHintText() in English leaked Han or empty: %q", hint)
	}
	for _, key := range []string{"ct.clip.perm_disabled", "ct.files.write_disabled", "ct.shell.disabled"} {
		if !strings.Contains(ctT(key), "Settings → Permissions →") {
			t.Fatalf("expected English Settings → Permissions → path in %s, got %q", key, ctT(key))
		}
	}
	if !strings.Contains(ErrNoAuthorizedDirs.Error(), "Settings") {
		t.Fatalf("expected English Settings guidance in ErrNoAuthorizedDirs, got %q", ErrNoAuthorizedDirs.Error())
	}

	SetActiveLang(LangZhHans)
	if !hanRe.MatchString(ErrNoAuthorizedDirs.Error()) {
		t.Fatalf("expected Chinese ErrNoAuthorizedDirs in zh-Hans mode, got %q", ErrNoAuthorizedDirs.Error())
	}
}

func TestV32_R2_P1_5_WSClientDynamicAcceptLanguageHeader(t *testing.T) {
	var currentLang atomic.Value
	currentLang.Store("zh-CN")

	var mu sync.Mutex
	var gotHeaders []string
	connCh := make(chan *websocket.Conn, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/client-tools/ws" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		gotHeaders = append(gotHeaders, r.Header.Get("Accept-Language"))
		mu.Unlock()

		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		connCh <- c
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	cli := NewWSClient(WSClientOptions{
		BaseURL:    srv.URL,
		InstanceID: "inst-v32-ws",
		HTTPClient: srv.Client(),
		GetAccessToken: func(context.Context) (string, error) {
			return "tok-v32", nil
		},
		GetCapabilities: func() protocol.ClientCapabilitiesDTO {
			return protocol.ClientCapabilitiesDTO{}
		},
		GetAcceptLanguage: func() string {
			return currentLang.Load().(string)
		},
		InitialBackoff: 20 * time.Millisecond,
		MaxBackoff:     50 * time.Millisecond,
		JitterFunc:     func() float64 { return 0 },
	})
	cli.Start(context.Background())
	defer cli.Close()

	// First connection sends Accept-Language: zh-CN
	var firstConn *websocket.Conn
	select {
	case firstConn = <-connCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for initial WS connection")
	}

	// Switch active language to en, force disconnect, verify reconnect sends Accept-Language: en
	currentLang.Store("en")
	_ = firstConn.Close(websocket.StatusGoingAway, "locale switch reconnect")

	select {
	case secondConn := <-connCh:
		_ = secondConn.Close(websocket.StatusNormalClosure, "done")
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for reconnected WS connection")
	}

	mu.Lock()
	headers := append([]string(nil), gotHeaders...)
	mu.Unlock()
	if len(headers) < 2 {
		t.Fatalf("expected at least 2 WS handshakes, got %v", headers)
	}
	if headers[0] != "zh-CN" || headers[1] != "en" {
		t.Fatalf("WS Accept-Language sequence = %v, want [zh-CN en ...]", headers)
	}
}
