package model

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

// makeMinimalVP8LWebP constructs a valid 1x1 lossless WebP (VP8L) image.
func makeMinimalVP8LWebP() []byte {
	// Standard 1x1 lossless WebP payload (VP8L bitstream)
	vp8l := []byte{
		0x2f, 0x00, 0x00, 0x00, 0x00, 0x10, 0x07, 0x10,
		0x11, 0x11, 0x88, 0x88, 0xfe, 0x07, 0x00,
	}
	riffSize := uint32(4 + 8 + len(vp8l))
	if len(vp8l)%2 == 1 {
		riffSize++
	}
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, riffSize)
	buf.WriteString("WEBP")
	buf.WriteString("VP8L")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(vp8l)))
	buf.Write(vp8l)
	if len(vp8l)%2 == 1 {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func TestV47ResolveServerURLPrecedenceAndLegacySQLiteIgnored(t *testing.T) {
	if got := ResolveServerURL("", ""); got != DefaultServerURL {
		t.Fatalf("expected default %q, got %q", DefaultServerURL, got)
	}
	if got := ResolveServerURL("", "http://127.0.0.1:18080/"); got != "http://127.0.0.1:18080" {
		t.Fatalf("expected env override stripped trailing slash, got %q", got)
	}
	if got := ResolveServerURL("https://staging.fairy.example///", "http://127.0.0.1:18080"); got != "https://staging.fairy.example" {
		t.Fatalf("expected CLI flag to beat env var, got %q", got)
	}
	if got := ResolveServerURL("not-a-url", "https://env.fairy.example/"); got != "https://env.fairy.example" {
		t.Fatalf("expected invalid flag to fall back to valid env, got %q", got)
	}
	if got := ResolveServerURL("ftp://bad.host", "javascript:alert(1)"); got != DefaultServerURL {
		t.Fatalf("expected invalid flag and env to fall back to default %q, got %q", DefaultServerURL, got)
	}

	// Verify SQLite never persists or restores stale local server_url
	dbPath := filepath.Join(t.TempDir(), "v47_server_url.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	prefs := LocalPrefs{
		ServerURL:      "http://127.0.0.1:9999",
		Appearance:     "dark",
		GlobalShortcut: "CommandOrControl+Shift+F",
		AutoUpdate:     true,
	}
	if err := st.SavePrefs(prefs); err != nil {
		t.Fatalf("SavePrefs: %v", err)
	}
	loaded, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	if loaded.ServerURL != DefaultServerURL {
		t.Fatalf("expected LoadPrefs to always return DefaultServerURL %q, got %q", DefaultServerURL, loaded.ServerURL)
	}
	if loaded.Appearance != "dark" {
		t.Fatalf("expected Appearance='dark' still persisted, got %q", loaded.Appearance)
	}
	_ = st.Close()
}

func TestV47AvatarValidationAndLifecycleAndMonotonicSync(t *testing.T) {
	pngA := makeTestPNG(t, 8, 8, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	pngB := makeTestPNG(t, 8, 8, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	jpgA := makeTestJPEG(t, 8, 8)
	webpA := makeMinimalVP8LWebP()

	if ct, err := ValidateAvatarBytes(pngA); err != nil || ct != "image/png" {
		t.Fatalf("expected valid PNG, got ct=%q err=%v", ct, err)
	}
	if ct, err := ValidateAvatarBytes(jpgA); err != nil || ct != "image/jpeg" {
		t.Fatalf("expected valid JPEG, got ct=%q err=%v", ct, err)
	}
	if ct, err := ValidateAvatarBytes(webpA); err != nil || ct != "image/webp" {
		t.Fatalf("expected valid WebP, got ct=%q err=%v", ct, err)
	}
	if _, err := ValidateAvatarBytes(nil); err == nil {
		t.Fatalf("expected empty avatar rejected")
	}
	if _, err := ValidateAvatarBytes(bytes.Repeat([]byte{0x89}, protocol.MaxUserAvatarBytes+1)); err == nil {
		t.Fatalf("expected oversized (>2 MiB) avatar rejected")
	}
	if _, err := ValidateAvatarBytes([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)); err == nil {
		t.Fatalf("expected SVG avatar rejected")
	}
	if _, err := ValidateAvatarBytes([]byte(`<html><body>not an image</body></html>`)); err == nil {
		t.Fatalf("expected HTML avatar rejected")
	}

	var mu sync.Mutex
	var storedBytes []byte
	var storedETag string
	var avatarVer int
	var slowFirstGet atomic.Bool
	firstGetStarted := make(chan struct{})
	releaseFirstGet := make(chan struct{})
	var getCalls atomic.Int32
	var notModifiedCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/me/avatar":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			avatarVer++
			storedBytes = append([]byte(nil), body...)
			storedETag = `"etag-v` + string(rune('0'+avatarVer)) + `"`
			url := "/v1/me/avatar?v=" + string(rune('0'+avatarVer))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.UserDTO{
					ID:        "u-v47",
					Email:     "zane@fairy.test",
					Nickname:  "Zane",
					Role:      protocol.RoleUser,
					Status:    protocol.UserStatusActive,
					AvatarURL: url,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me/avatar":
			call := getCalls.Add(1)
			if call == 1 && slowFirstGet.Load() {
				close(firstGetStarted)
				<-releaseFirstGet
				w.Header().Set("Content-Type", "image/png")
				w.Header().Set("ETag", `"stale-etag"`)
				_, _ = w.Write(pngA)
				return
			}
			mu.Lock()
			data := append([]byte(nil), storedBytes...)
			etag := storedETag
			mu.Unlock()
			if len(data) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if etag != "" && r.Header.Get("If-None-Match") == etag {
				notModifiedCalls.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", etag)
			_, _ = w.Write(data)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/me/avatar":
			mu.Lock()
			storedBytes = nil
			storedETag = ""
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.UserDTO{
					ID:        "u-v47",
					Email:     "zane@fairy.test",
					Nickname:  "Zane",
					Role:      protocol.RoleUser,
					Status:    protocol.UserStatusActive,
					AvatarURL: "",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "v47_avatar.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v47", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	// 1. Upload PNG -> immediately populates UserAvatar & SQLite cache
	user, err := app.UploadMyAvatar(context.Background(), pngA)
	if err != nil {
		t.Fatalf("UploadMyAvatar: %v", err)
	}
	if user.AvatarURL == "" {
		t.Fatalf("expected non-empty AvatarURL after upload")
	}
	snap := app.UserAvatar.Peek()
	if !bytes.Equal(snap.Data, pngA) {
		t.Fatalf("expected UserAvatar bytes to match uploaded PNG immediately")
	}

	// 2. Re-open SQLite and verify HydrateFromCache restores avatar offline
	p, _ := st.LoadPrefs()
	p.LastUserID = "u-v47"
	_ = st.SavePrefs(p)
	app2 := NewAppState(st, client, secrets)
	defer app2.Shutdown()
	if !app2.HydrateFromCache() {
		t.Fatalf("expected HydrateFromCache() == true")
	}
	if !bytes.Equal(app2.UserAvatar.Peek().Data, pngA) {
		t.Fatalf("expected HydrateFromCache to restore cached avatar bytes from SQLite")
	}

	// 3. Monotonic sequence guard: slow stale fetch MUST NOT overwrite newer avatar
	slowFirstGet.Store(true)
	staleUser := protocol.UserDTO{ID: "u-v47", Email: "zane@fairy.test", Nickname: "Zane", AvatarURL: "/v1/me/avatar?v=stale"}
	newerUser := protocol.UserDTO{ID: "u-v47", Email: "zane@fairy.test", Nickname: "Zane", AvatarURL: "/v1/me/avatar?v=2"}
	mu.Lock()
	storedBytes = pngB
	storedETag = `"etag-v2"`
	mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		app.SyncUserAvatar(context.Background(), staleUser)
	}()
	<-firstGetStarted
	// Newer avatar sync completes BEFORE the slow stale fetch finishes
	app.SyncUserAvatar(context.Background(), newerUser)
	if !bytes.Equal(app.UserAvatar.Peek().Data, pngB) {
		t.Fatalf("expected newer avatar pngB active")
	}
	// Release slow stale fetch -> must be discarded!
	close(releaseFirstGet)
	wg.Wait()
	if !bytes.Equal(app.UserAvatar.Peek().Data, pngB) {
		t.Fatalf("stale out-of-order SyncUserAvatar overwrote newer avatar!")
	}

	// 4. Subsequent sync with updated URL & matching ETag hits 304 Not Modified cleanly
	revalidatedUser := protocol.UserDTO{ID: "u-v47", Email: "zane@fairy.test", Nickname: "Zane", AvatarURL: "/v1/me/avatar?v=2-revalidated"}
	app.SyncUserAvatar(context.Background(), revalidatedUser)
	if notModifiedCalls.Load() < 1 {
		t.Fatalf("expected ETag If-None-Match 304 Not Modified on avatar revalidation")
	}
	if !bytes.Equal(app.UserAvatar.Peek().Data, pngB) {
		t.Fatalf("expected cached pngB preserved after 304")
	}

	// 5. DeleteMyAvatar clears UserAvatar and SQLite cache
	if _, err := app.DeleteMyAvatar(context.Background()); err != nil {
		t.Fatalf("DeleteMyAvatar: %v", err)
	}
	if len(app.UserAvatar.Peek().Data) != 0 {
		t.Fatalf("expected UserAvatar cleared after DeleteMyAvatar")
	}
	if _, _, cached, err := st.LoadUserAvatar("u-v47"); err != nil || len(cached) != 0 {
		t.Fatalf("expected SQLite avatar cache cleared after DeleteMyAvatar, len=%d err=%v", len(cached), err)
	}
	_ = st.Close()
}

func TestV47ChangePasswordAndLogoutAllEndpoints(t *testing.T) {
	var changePwdCalls atomic.Int32
	var logoutCalls atomic.Int32
	var logoutAllCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/change-password":
			var req protocol.ChangePasswordRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.CurrentPassword != "old-secret-123" || req.NewPassword != "new-secret-456" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid current password"})
				return
			}
			changePwdCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.ChangePasswordResponse{OK: true, RevokedOtherSessions: 2},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			logoutCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout-all":
			logoutAllCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v47_auth.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-auth", secrets, srv.Client())
	_ = client.SetTokens("access-1", time.Now().Add(time.Hour), "refresh-1")
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	resp, err := app.ChangePassword(context.Background(), "old-secret-123", "new-secret-456")
	if err != nil || !resp.OK || resp.RevokedOtherSessions != 2 || changePwdCalls.Load() != 1 {
		t.Fatalf("ChangePassword unexpected result: resp=%+v err=%v calls=%d", resp, err, changePwdCalls.Load())
	}

	app.Logout(context.Background(), false)
	if logoutCalls.Load() != 1 || logoutAllCalls.Load() != 0 {
		t.Fatalf("expected /v1/auth/logout called once, got logout=%d logoutAll=%d", logoutCalls.Load(), logoutAllCalls.Load())
	}

	_ = client.SetTokens("access-2", time.Now().Add(time.Hour), "refresh-2")
	app.Logout(context.Background(), true)
	if logoutAllCalls.Load() != 1 {
		t.Fatalf("expected /v1/auth/logout-all called once, got %d", logoutAllCalls.Load())
	}
}

func TestV47DefaultFairyAutoSelectedOnBootstrap(t *testing.T) {
	now := time.Now().UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.SyncBootstrapResponse{
					User: protocol.UserDTO{
						ID:       "u-fairy",
						Email:    "fairy@fairy.test",
						Nickname: "Zane",
						Role:     protocol.RoleUser,
						Status:   protocol.UserStatusActive,
					},
					Bots: []protocol.BotDTO{
						{ID: "bot-other", UserID: "u-fairy", Name: "Research", AvatarIcon: "search", AvatarColor: "sky", IsDefault: false, UpdatedAt: now},
						{ID: "bot-fairy-default", UserID: "u-fairy", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, UpdatedAt: now},
					},
					Models: []protocol.ModelDTO{
						{ID: "m1", DisplayName: "Model 1", IsEnabled: true},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-fairy-default/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []protocol.MessageDTO{}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []protocol.MemoryDTO{}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v47_fairy.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-fairy", secrets, srv.Client())
	_ = client.SetTokens("tok-a", time.Now().Add(time.Hour), "tok-r")
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	if err := app.BootstrapAndSync(context.Background()); err != nil {
		t.Fatalf("BootstrapAndSync: %v", err)
	}
	if got := app.SelectedBotID.Peek(); got != "bot-fairy-default" {
		t.Fatalf("expected default Fairy bot auto-selected, got %q", got)
	}
}

func TestV47CrossAccountStaleAvatarUploadIgnored(t *testing.T) {
	pngA := makeTestPNG(t, 8, 8, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	uploadStarted := make(chan struct{})
	releaseUpload := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut && r.URL.Path == "/v1/me/avatar" {
			close(uploadStarted)
			<-releaseUpload
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.UserDTO{
					ID: "user-A", Email: "a@fairy.test", Nickname: "Alice",
					Role: protocol.RoleUser, Status: protocol.UserStatusActive, AvatarURL: "/v1/me/avatar?v=a1",
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v47_cross_account.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-xacct", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	// Seed User A active session
	app.setCachedUserID("user-A")
	app.CurrentUser.Set(&protocol.UserDTO{ID: "user-A", Email: "a@fairy.test", Nickname: "Alice", Status: protocol.UserStatusActive})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = app.UploadMyAvatar(context.Background(), pngA)
	}()
	<-uploadStarted

	// Account switches to User B BEFORE User A's upload completes
	app.setCachedUserID("user-B")
	app.CurrentUser.Set(&protocol.UserDTO{ID: "user-B", Email: "b@fairy.test", Nickname: "Bob", Status: protocol.UserStatusActive})
	app.UserAvatar.Set(UserAvatarSnapshot{Version: 99})

	close(releaseUpload)
	wg.Wait()

	// User B must NOT receive User A's avatar or profile!
	if u := app.CurrentUser.Peek(); u == nil || u.ID != "user-B" {
		t.Fatalf("stale User A upload clobbered User B CurrentUser: %+v", u)
	}
	if len(app.UserAvatar.Peek().Data) != 0 {
		t.Fatalf("stale User A upload leaked avatar bytes into User B!")
	}
}

func makeSyntheticPNGDimsModel(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, w)
	_ = binary.Write(&ihdr, binary.BigEndian, h)
	ihdr.Write([]byte{8, 2, 0, 0, 0})
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	buf.Write(ihdr.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))
	return buf.Bytes()
}

func makeVP8XStubModel(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+10))
	buf.WriteString("WEBP")
	buf.WriteString("VP8X")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(10))
	wMinus := w - 1
	hMinus := h - 1
	buf.Write([]byte{
		0x00, 0x00, 0x00, 0x00,
		byte(wMinus), byte(wMinus >> 8), byte(wMinus >> 16),
		byte(hMinus), byte(hMinus >> 8), byte(hMinus >> 16),
	})
	return buf.Bytes()
}

func TestV47LogoutClearsLocalSQLiteAndRestoreSessionForcesGateLogin(t *testing.T) {
	pngA := makeTestPNG(t, 8, 8, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	now := time.Now().UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.AuthTokenResponse{
					AccessToken:      "acc-1",
					AccessExpiresAt:  now.Add(time.Hour),
					RefreshToken:     "ref-1",
					RefreshExpiresAt: now.Add(24 * time.Hour),
					User: protocol.UserDTO{
						ID: "u-p0", Email: "p0@fairy.test", Nickname: "Alice",
						Role: protocol.RoleUser, Status: protocol.UserStatusActive,
						AvatarURL: "/v1/users/u-p0/avatar?v=1",
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.SyncBootstrapResponse{
					User: protocol.UserDTO{
						ID: "u-p0", Email: "p0@fairy.test", Nickname: "Alice",
						Role: protocol.RoleUser, Status: protocol.UserStatusActive,
						AvatarURL: "/v1/users/u-p0/avatar?v=1",
					},
					Bots: []protocol.BotDTO{
						{ID: "bot-fairy", UserID: "u-p0", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, UpdatedAt: now},
					},
					Models: []protocol.ModelDTO{{ID: "m1", DisplayName: "Model 1", IsEnabled: true}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me/avatar":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"p0-etag"`)
			_, _ = w.Write(pngA)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-fairy/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"items": []protocol.MessageDTO{{ID: "m-1", BotID: "bot-fairy", Seq: 1, Role: protocol.MessageRoleUser, Content: "secret chat", CreatedAt: now}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []protocol.MemoryDTO{}}})
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/auth/logout" || r.URL.Path == "/v1/auth/logout-all"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for _, allDevices := range []bool{false, true} {
		dbPath := filepath.Join(t.TempDir(), "p0_logout.db")
		st, err := OpenLocalStore(dbPath)
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		secrets := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-p0", secrets, srv.Client())
		app := NewAppState(st, client, secrets)

		if err := app.Login(context.Background(), "p0@fairy.test", "Password123!"); err != nil {
			t.Fatalf("Login: %v", err)
		}
		// Ensure avatar is persisted in SQLite before logout
		app.SyncUserAvatar(context.Background(), *app.CurrentUser.Peek())
		if len(app.UserAvatar.Peek().Data) == 0 || len(app.Bots.Peek()) == 0 {
			t.Fatalf("expected user avatar & bots hydrated before logout")
		}

		// Logout (current device or all devices) MUST clear tokens, SQLite user data, and LastUserID
		app.Logout(context.Background(), allDevices)
		if app.Gate.Peek() != GateLogin || app.CurrentUser.Peek() != nil || len(app.Bots.Peek()) != 0 || len(app.UserAvatar.Peek().Data) != 0 {
			t.Fatalf("expected clean GateLogin state after Logout(all=%v)", allDevices)
		}
		app.Shutdown()
		_ = st.Close()

		// Simulate app restart: re-open SQLite with same secret store
		st2, err := OpenLocalStore(dbPath)
		if err != nil {
			t.Fatalf("re-open SQLite: %v", err)
		}
		client2 := NewClient(srv.URL, "dev-p0", secrets, srv.Client())
		app2 := NewAppState(st2, client2, secrets)
		if app2.HydrateFromCache() {
			t.Fatalf("HydrateFromCache() must return false after Logout(all=%v) cleared SQLite", allDevices)
		}
		if err := app2.RestoreSession(context.Background()); err != nil {
			t.Fatalf("RestoreSession: %v", err)
		}
		if app2.Gate.Peek() != GateLogin || app2.CurrentUser.Peek() != nil || len(app2.Bots.Peek()) != 0 || len(app2.UserAvatar.Peek().Data) != 0 {
			t.Fatalf("after restart post-Logout(all=%v), expected GateLogin & empty data, got gate=%s user=%+v bots=%d",
				allDevices, app2.Gate.Peek(), app2.CurrentUser.Peek(), len(app2.Bots.Peek()))
		}
		app2.Shutdown()
		_ = st2.Close()
	}

	// Also verify legacy stale cache WITHOUT refresh token cannot remain on GateReady after RestoreSession
	dbPath := filepath.Join(t.TempDir(), "p0_stale_cache.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	_ = st.SaveUser(protocol.UserDTO{ID: "u-stale", Email: "stale@fairy.test", Nickname: "Stale", Status: protocol.UserStatusActive})
	p, _ := st.LoadPrefs()
	p.LastUserID = "u-stale"
	_ = st.SavePrefs(p)
	secrets := NewMemorySecretStore() // empty — no refresh token
	client := NewClient(srv.URL, "dev-stale", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()
	_ = app.HydrateFromCache()
	if err := app.RestoreSession(context.Background()); err != nil {
		t.Fatalf("RestoreSession: %v", err)
	}
	if app.Gate.Peek() != GateLogin || app.CurrentUser.Peek() != nil {
		t.Fatalf("RestoreSession without refresh token must force GateLogin, got gate=%s user=%+v", app.Gate.Peek(), app.CurrentUser.Peek())
	}
}

func TestV47AvatarDimensionVP8XAndPassword128Limits(t *testing.T) {
	if _, err := ValidateAvatarBytes(makeSyntheticPNGDimsModel(5000, 5000)); err == nil {
		t.Fatal("expected 5000x5000 PNG rejected on desktop")
	}
	if _, err := ValidateAvatarBytes(makeVP8XStubModel(64, 64)); err == nil {
		t.Fatal("expected 30-byte VP8X stub rejected on desktop")
	}
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p15_pwd.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:1", "dev", secrets, nil), secrets)
	defer app.Shutdown()
	if _, err := app.ChangePassword(context.Background(), "OldPass123!", strings.Repeat("a", 129)); err == nil {
		t.Fatal("expected >128 char new password rejected by ChangePassword")
	}
}

func TestV47CrossAccountEmptyAvatarAndUserUpdatedIgnored(t *testing.T) {
	pngB := makeTestPNG(t, 8, 8, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v47_xacct_empty.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:1", "dev", secrets, nil), secrets)
	defer app.Shutdown()

	// Active account is user-B with an existing avatar
	userB := protocol.UserDTO{
		ID: "user-B", Email: "b@fairy.test", Nickname: "Bob",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
		AvatarURL: "/v1/users/user-B/avatar?v=1",
	}
	app.setCachedUserID("user-B")
	app.CurrentUser.Set(&userB)
	_ = st.SaveUser(userB)
	_ = st.SaveUserAvatar("user-B", userB.AvatarURL, `"etag-b"`, pngB)
	app.hydrateUserAvatarFromStore(userB)
	if !bytes.Equal(app.UserAvatar.Peek().Data, pngB) {
		t.Fatal("expected user-B avatar hydrated")
	}

	userAEmpty := protocol.UserDTO{
		ID: "user-A", Email: "a@fairy.test", Nickname: "Alice",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
		AvatarURL: "",
	}
	rawUserA, _ := json.Marshal(userAEmpty)
	rawUserAUpdated, _ := json.Marshal(protocol.UserUpdatedEventData{User: userAEmpty})

	// Concurrently fire cross-account empty-avatar SyncUserAvatar, SyncEntityUserState, and UserEventUserUpdated
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			app.SyncUserAvatar(context.Background(), userAEmpty)
		}()
		go func() {
			defer wg.Done()
			app.applySyncEvent(context.Background(), protocol.SyncEventDTO{
				EntityType: protocol.SyncEntityUserState,
				EntityID:   "user-A",
				Op:         protocol.SyncOpUpsert,
				Payload:    userAEmpty,
			})
		}()
		go func() {
			defer wg.Done()
			app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
				Event:  protocol.UserEventUserUpdated,
				UserID: "user-A",
			}, rawUserAUpdated)
		}()
	}
	_ = rawUserA
	wg.Wait()

	// user-B's CurrentUser, UserAvatar, and SQLite avatar row MUST remain untouched!
	if u := app.CurrentUser.Peek(); u == nil || u.ID != "user-B" {
		t.Fatalf("cross-account event overwrote user-B CurrentUser: %+v", u)
	}
	if !bytes.Equal(app.UserAvatar.Peek().Data, pngB) {
		t.Fatalf("cross-account empty avatar wiped user-B UserAvatar!")
	}
	if _, _, cached, err := st.LoadUserAvatar("user-B"); err != nil || !bytes.Equal(cached, pngB) {
		t.Fatalf("cross-account empty avatar corrupted user-B SQLite avatar: err=%v len=%d", err, len(cached))
	}
}
