package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func encodeTestPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func encodeTestJPEG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func encodeTestWebP() []byte {
	var buf bytes.Buffer
	chunkPayload := []byte{0x2F, 0x07, 0x00, 0x00, 0x00, 0x00}
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+len(chunkPayload)))
	buf.WriteString("WEBP")
	buf.WriteString("VP8L")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(chunkPayload)))
	buf.Write(chunkPayload)
	return buf.Bytes()
}

func doMultipartAvatarUpload(t *testing.T, baseURL, method, path, token, fieldName, filename, fakeContentType string, payload []byte) (*http.Response, []byte) {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="`+fieldName+`"; filename="`+filename+`"`)
	if fakeContentType != "" {
		h.Set("Content-Type", fakeContentType)
	}
	part, err := w.CreatePart(h)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatalf("part.Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("multipart close: %v", err)
	}

	req, err := http.NewRequest(method, baseURL+path, &body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do multipart upload: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return resp, raw
}

func doRawRequest(t *testing.T, method, url, token, contentType, ifNoneMatch string, body []byte) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do raw request: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return resp, raw
}

func subscribeUserEventsSSE(t *testing.T, baseURL, token string) (<-chan protocol.UserEventEnvelope, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/sync/events", nil)
	if err != nil {
		t.Fatalf("new sse request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect /v1/sync/events: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("/v1/sync/events status=%d", resp.StatusCode)
	}
	ch := make(chan protocol.UserEventEnvelope, 64)
	go func() {
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var env protocol.UserEventEnvelope
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env) == nil {
					ch <- env
				}
			}
		}
	}()
	return ch, cancel
}

func waitForUserEvent(t *testing.T, ch <-chan protocol.UserEventEnvelope, want protocol.UserEventType) protocol.UserEventEnvelope {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Event == want {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SSE event %s", want)
		}
	}
}

func TestE2E_V18_UserAvatar_Upload_ETag_Security_Isolation_AndSync(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Register & approve Alice and Bob.
	_, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "alice-v18@fairy.test",
		Password: "Password123!",
		Nickname: "Alice",
	})
	aliceID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/users/"+aliceID+"/approve", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve alice: %d %s", resp.StatusCode, raw)
	}

	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "bob-v18@fairy.test",
		Password: "Password123!",
		Nickname: "Bob",
	})
	bobID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+bobID+"/approve", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve bob: %d %s", resp.StatusCode, raw)
	}

	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "alice-v18@fairy.test",
		Password: "Password123!",
		DeviceID: "alice-mac",
		Platform: protocol.PlatformMacOS,
	})
	aliceAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "bob-v18@fairy.test",
		Password: "Password123!",
		DeviceID: "bob-mac",
		Platform: protocol.PlatformMacOS,
	})
	bobAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Subscribe Alice to SSE /v1/sync/events for multi-device avatar sync verification.
	aliceEvents, cancelSSE := subscribeUserEventsSSE(t, env.server.URL, aliceAuth.AccessToken)
	defer cancelSSE()

	// 1. Before setting avatar, GET returns 404, DELETE is idempotent 200 with empty avatar_url.
	resp, _ = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 when avatar not set, got %d", resp.StatusCode)
	}
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/me/avatar", aliceAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("idempotent DELETE /v1/me/avatar failed: %d %s", resp.StatusCode, raw)
	}
	if u := decodeEnvelope[protocol.UserDTO](t, raw).Data; u.AvatarURL != "" {
		t.Fatalf("expected empty avatar_url after idempotent delete, got %q", u.AvatarURL)
	}
	waitForUserEvent(t, aliceEvents, protocol.UserEventUserUpdated)

	// 2. Security validation: reject SVG spoofed as PNG, HTML/script, corrupted PNG, and >2 MiB file.
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert('xss')</script></svg>`)
	resp, raw = doMultipartAvatarUpload(t, env.server.URL, http.MethodPut, "/v1/me/avatar", aliceAuth.AccessToken, "avatar", "evil.png", "image/png", svgBytes)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for spoofed SVG, got %d %s", resp.StatusCode, raw)
	}

	resp, raw = doRawRequest(t, http.MethodPut, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "image/png", "", []byte("<html><script>alert(1)</script></html>"))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for HTML payload, got %d %s", resp.StatusCode, raw)
	}

	pngBytes := encodeTestPNG(t, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	oversized := append(append([]byte(nil), pngBytes...), bytes.Repeat([]byte{0x41}, protocol.MaxUserAvatarBytes)...)
	resp, raw = doMultipartAvatarUpload(t, env.server.URL, http.MethodPut, "/v1/me/avatar", aliceAuth.AccessToken, "avatar", "huge.png", "image/png", oversized)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >2 MiB avatar, got %d %s", resp.StatusCode, raw)
	}

	// 3. Upload valid PNG via PUT /v1/me/avatar multipart field "avatar" (with wrong client Content-Type to verify sniffing).
	resp, raw = doMultipartAvatarUpload(t, env.server.URL, http.MethodPut, "/v1/me/avatar", aliceAuth.AccessToken, "avatar", "pic.bin", "application/octet-stream", pngBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload PNG failed: %d %s", resp.StatusCode, raw)
	}
	uPNG := decodeEnvelope[protocol.UserDTO](t, raw).Data
	if !strings.HasPrefix(uPNG.AvatarURL, "/v1/users/"+aliceID+"/avatar?v=") || uPNG.AvatarUpdatedAt == nil {
		t.Fatalf("unexpected PNG UserDTO avatar metadata: %+v", uPNG)
	}
	waitForUserEvent(t, aliceEvents, protocol.UserEventUserUpdated)

	// Fetch via /v1/me/avatar and /v1/users/{id}/avatar, verify security headers & ETag 304.
	resp, body := doRawRequest(t, http.MethodGet, env.server.URL+uPNG.AvatarURL, aliceAuth.AccessToken, "", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET avatar URL status=%d", resp.StatusCode)
	}
	if gotCT := resp.Header.Get("Content-Type"); gotCT != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", gotCT)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header: %q", resp.Header.Get("X-Content-Type-Options"))
	}
	if resp.Header.Get("Cache-Control") != "private, max-age=3600" {
		t.Fatalf("unexpected Cache-Control: %q", resp.Header.Get("Cache-Control"))
	}
	etag := resp.Header.Get("ETag")
	if etag == "" || !bytes.Equal(body, pngBytes) {
		t.Fatalf("unexpected avatar body or empty ETag: etag=%q bodyLen=%d", etag, len(body))
	}

	// If-None-Match -> 304 Not Modified.
	resp, body = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "", etag, nil)
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("expected 304 Not Modified with empty body, got status=%d len=%d", resp.StatusCode, len(body))
	}

	// 4. Privacy isolation: unauthenticated gets 401; Bob cannot read Alice's avatar (403); Owner CAN read Alice's avatar (200).
	resp, _ = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/users/"+aliceID+"/avatar", "", "", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated avatar GET, got %d", resp.StatusCode)
	}
	resp, _ = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/users/"+aliceID+"/avatar", bobAuth.AccessToken, "", "", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when Bob fetches Alice's avatar, got %d", resp.StatusCode)
	}
	resp, body = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/users/"+aliceID+"/avatar", ownerAuth.AccessToken, "", "", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, pngBytes) {
		t.Fatalf("expected owner to read Alice's avatar, got status=%d len=%d", resp.StatusCode, len(body))
	}

	// 5. Replace with valid JPEG via POST /v1/me/avatar multipart field "file".
	jpegBytes := encodeTestJPEG(t, color.RGBA{R: 29, G: 132, B: 255, A: 255})
	resp, raw = doMultipartAvatarUpload(t, env.server.URL, http.MethodPost, "/v1/me/avatar", aliceAuth.AccessToken, "file", "avatar.jpg", "image/jpeg", jpegBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload JPEG failed: %d %s", resp.StatusCode, raw)
	}
	uJPEG := decodeEnvelope[protocol.UserDTO](t, raw).Data
	if uJPEG.AvatarURL == "" || uJPEG.AvatarURL == uPNG.AvatarURL {
		t.Fatalf("expected avatar_url version to advance on replace: old=%q new=%q", uPNG.AvatarURL, uJPEG.AvatarURL)
	}
	waitForUserEvent(t, aliceEvents, protocol.UserEventUserUpdated)
	resp, body = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "", "", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" || !bytes.Equal(body, jpegBytes) {
		t.Fatalf("expected image/jpeg after replace, got status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// 6. Replace with valid WebP via raw binary PUT /v1/me/avatar.
	webpBytes := encodeTestWebP()
	resp, raw = doRawRequest(t, http.MethodPut, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "application/octet-stream", "", webpBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload WebP failed: %d %s", resp.StatusCode, raw)
	}
	waitForUserEvent(t, aliceEvents, protocol.UserEventUserUpdated)
	resp, body = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "", "", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/webp" || !bytes.Equal(body, webpBytes) {
		t.Fatalf("expected image/webp after raw upload, got status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// 7. DELETE /v1/me/avatar clears avatar_url, broadcasts user_updated, and subsequent GET returns 404.
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/me/avatar", aliceAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /v1/me/avatar failed: %d %s", resp.StatusCode, raw)
	}
	uDel := decodeEnvelope[protocol.UserDTO](t, raw).Data
	if uDel.AvatarURL != "" || uDel.AvatarUpdatedAt != nil {
		t.Fatalf("expected empty avatar metadata after delete, got %+v", uDel)
	}
	waitForUserEvent(t, aliceEvents, protocol.UserEventUserUpdated)

	resp, _ = doRawRequest(t, http.MethodGet, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after avatar deletion, got %d", resp.StatusCode)
	}
}

func TestE2E_V18_ChangePassword_KeepsCurrentSession_RevokesOthers_AndLogoutAll(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	_, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "carol-v18@fairy.test",
		Password: "OldPassword123!",
		Nickname: "Carol",
	})
	carolID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	env.doJSON(t, http.MethodPost, "/v1/admin/users/"+carolID+"/approve", ownerAuth.AccessToken, nil)

	// Carol logs in on Device 1 and Device 2.
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "carol-v18@fairy.test",
		Password: "OldPassword123!",
		DeviceID: "carol-dev-1",
		Platform: protocol.PlatformMacOS,
	})
	dev1 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "carol-v18@fairy.test",
		Password: "OldPassword123!",
		DeviceID: "carol-dev-2",
		Platform: protocol.PlatformWindows,
	})
	dev2 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Wrong current password -> rejected with clear Chinese message.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/change-password", dev1.AccessToken, protocol.ChangePasswordRequest{
		CurrentPassword: "WrongPassword999!",
		NewPassword:     "NewPassword456!",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for wrong current_password, got %d %s", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), "当前密码不正确") {
		t.Fatalf("expected Chinese error message for wrong password, got %s", raw)
	}

	// Too short new password -> 400.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/change-password", dev1.AccessToken, protocol.ChangePasswordRequest{
		CurrentPassword: "OldPassword123!",
		NewPassword:     "short",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for short new_password, got %d %s", resp.StatusCode, raw)
	}

	// Same as current password -> 400.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/change-password", dev1.AccessToken, protocol.ChangePasswordRequest{
		CurrentPassword: "OldPassword123!",
		NewPassword:     "OldPassword123!",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unchanged password, got %d %s", resp.StatusCode, raw)
	}

	// Valid self-service password change from Device 1.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/change-password", dev1.AccessToken, protocol.ChangePasswordRequest{
		CurrentPassword: "OldPassword123!",
		NewPassword:     "NewPassword456!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("change-password failed: %d %s", resp.StatusCode, raw)
	}
	cpResp := decodeEnvelope[protocol.ChangePasswordResponse](t, raw).Data
	if !cpResp.OK || cpResp.RevokedOtherSessions != 1 {
		t.Fatalf("unexpected ChangePasswordResponse: %+v", cpResp)
	}

	// Device 1's current session MUST remain active (both access token and refresh token work!).
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/auth/me", dev1.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected device 1 access token to stay valid after change-password, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: dev1.RefreshToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected device 1 refresh token to stay valid after change-password, got %d %s", resp.StatusCode, raw)
	}
	dev1Rotated := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Device 2's session MUST be immediately revoked (both access token and refresh token fail 401!).
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/auth/me", dev2.AccessToken, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected device 2 access token revoked immediately after change-password, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: dev2.RefreshToken,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected device 2 refresh token revoked after change-password, got %d %s", resp.StatusCode, raw)
	}

	// Old password login fails; new password login succeeds on Device 3.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "carol-v18@fairy.test",
		Password: "OldPassword123!",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected old password login rejected, got %d", resp.StatusCode)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "carol-v18@fairy.test",
		Password: "NewPassword456!",
		DeviceID: "carol-dev-3",
		Platform: protocol.PlatformLinux,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("new password login failed: %d %s", resp.StatusCode, raw)
	}
	dev3 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Explicit POST /v1/auth/logout on Device 3 revokes only Device 3; Device 1 stays logged in.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/logout", dev3.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout dev3 failed: %d %s", resp.StatusCode, raw)
	}
	resp, _ = env.doJSON(t, http.MethodGet, "/v1/auth/me", dev3.AccessToken, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected dev3 access token revoked after logout, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodGet, "/v1/auth/me", dev1Rotated.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected dev1 to remain valid after dev3 logout, got %d", resp.StatusCode)
	}

	// Log in on Device 4, subscribe SSE, then call POST /v1/auth/logout-all from Device 1.
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "carol-v18@fairy.test",
		Password: "NewPassword456!",
		DeviceID: "carol-dev-4",
		Platform: protocol.PlatformMacOS,
	})
	dev4 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data
	carolEvents, cancelSSE := subscribeUserEventsSSE(t, env.server.URL, dev4.AccessToken)
	defer cancelSSE()

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/logout-all", dev1Rotated.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/auth/logout-all failed: %d %s", resp.StatusCode, raw)
	}
	waitForUserEvent(t, carolEvents, protocol.UserEventAccountRevoked)

	// Both Device 1 and Device 4 are immediately invalidated.
	for name, tok := range map[string]protocol.AuthTokenResponse{"dev1": dev1Rotated, "dev4": dev4} {
		resp, _ = env.doJSON(t, http.MethodGet, "/v1/auth/me", tok.AccessToken, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s access token should be 401 after logout-all, got %d", name, resp.StatusCode)
		}
		resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
			RefreshToken: tok.RefreshToken,
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s refresh token should be 401 after logout-all, got %d", name, resp.StatusCode)
		}
	}
}

func TestE2E_V18_DefaultFairyBot_Owner_ApprovedUser_AndConcurrentLegacyBootstrap(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// 1. Initial owner MUST have exactly 1 protected default 'Fairy' bot (spark + emerald), undeletable.
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/sync/bootstrap", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner bootstrap failed: %d %s", resp.StatusCode, raw)
	}
	ownerBoot := decodeEnvelope[protocol.SyncBootstrapResponse](t, raw).Data
	if len(ownerBoot.Bots) != 1 {
		t.Fatalf("expected owner to have 1 default Fairy bot, got %d", len(ownerBoot.Bots))
	}
	ownerFairy := ownerBoot.Bots[0]
	if ownerFairy.Name != "Fairy" || !ownerFairy.IsDefault || ownerFairy.AvatarIcon != protocol.DefaultBotAvatarIcon || ownerFairy.AvatarColor != protocol.DefaultBotAvatarColor {
		t.Fatalf("unexpected owner default bot: %+v", ownerFairy)
	}
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/bots/"+ownerFairy.ID, ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("owner default Fairy must not be deletable, got %d", resp.StatusCode)
	}

	// 2. Newly approved user MUST have exactly 1 protected default 'Fairy' bot.
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "dave-v18@fairy.test",
		Password: "Password123!",
		Nickname: "Dave",
	})
	daveID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+daveID+"/approve", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve dave: %d %s", resp.StatusCode, raw)
	}
	approveResp := decodeEnvelope[protocol.AdminApproveUserResponse](t, raw).Data
	if approveResp.DefaultBot == nil || approveResp.DefaultBot.Name != "Fairy" || !approveResp.DefaultBot.IsDefault {
		t.Fatalf("expected default Fairy bot on approve, got %+v", approveResp.DefaultBot)
	}
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "dave-v18@fairy.test",
		Password: "Password123!",
	})
	daveAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", daveAuth.AccessToken, nil)
	daveBots := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots
	if len(daveBots) != 1 || daveBots[0].ID != approveResp.DefaultBot.ID {
		t.Fatalf("expected single Fairy bot for Dave, got %+v", daveBots)
	}
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/bots/"+daveBots[0].ID, daveAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("dave default Fairy must not be deletable, got %d", resp.StatusCode)
	}

	// 3. Legacy active user seeded directly into store with ZERO bots:
	// concurrent /v1/sync/bootstrap and /v1/bots calls must idempotently provision strictly 1 unique 'Fairy' bot!
	pwHash, err := auth.HashPassword("LegacyPass123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	legacyUser, err := env.store.CreateUser(context.Background(), store.User{
		Email:        "legacy-nobot@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "Legacy",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("seed legacy user: %v", err)
	}

	// Issue a valid access token for legacy user without going through login yet so bots remain empty until concurrent requests hit.
	legacySess, err := env.store.CreateSession(context.Background(), store.UserSession{
		UserID:           legacyUser.ID,
		RefreshTokenHash: auth.HashToken("legacy-refresh-token"),
		DeviceID:         "legacy-dev",
		Platform:         protocol.PlatformMacOS,
		ExpiresAt:        time.Now().UTC().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("create legacy session: %v", err)
	}
	legacyToken, _, err := env.app.AuthSvc.Signer().SignAccessTokenWithSession(legacyUser.ID, legacyUser.Role, legacyUser.TokenVersion, legacySess.ID, 15*time.Minute)
	if err != nil {
		t.Fatalf("sign legacy token: %v", err)
	}

	const concurrency = 12
	botIDs := make([]string, concurrency)
	errs := make([]error, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				r, b := env.doJSON(t, http.MethodGet, "/v1/sync/bootstrap", legacyToken, nil)
				if r.StatusCode != http.StatusOK {
					errs[idx] = io.ErrUnexpectedEOF
					return
				}
				boot := decodeEnvelope[protocol.SyncBootstrapResponse](t, b).Data
				if len(boot.Bots) != 1 || boot.Bots[0].Name != "Fairy" || !boot.Bots[0].IsDefault || boot.Bots[0].AvatarIcon != protocol.DefaultBotAvatarIcon || boot.Bots[0].AvatarColor != protocol.DefaultBotAvatarColor {
					errs[idx] = io.ErrShortWrite
					return
				}
				botIDs[idx] = boot.Bots[0].ID
			} else {
				r, b := env.doJSON(t, http.MethodGet, "/v1/bots", legacyToken, nil)
				if r.StatusCode != http.StatusOK {
					errs[idx] = io.ErrUnexpectedEOF
					return
				}
				list := decodeEnvelope[protocol.ListBotsResponse](t, b).Data
				if len(list.Bots) != 1 || list.Bots[0].Name != "Fairy" || !list.Bots[0].IsDefault || list.Bots[0].AvatarIcon != protocol.DefaultBotAvatarIcon || list.Bots[0].AvatarColor != protocol.DefaultBotAvatarColor {
					errs[idx] = io.ErrShortWrite
					return
				}
				botIDs[idx] = list.Bots[0].ID
			}
		}(i)
	}
	wg.Wait()

	for i := 0; i < concurrency; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent worker %d failed: %v", i, errs[i])
		}
		if botIDs[i] == "" || botIDs[i] != botIDs[0] {
			t.Fatalf("concurrent provisioning produced inconsistent default Fairy IDs: %v", botIDs)
		}
	}

	// Verify final list has strictly 1 Fairy and deleting it returns 403.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", legacyToken, nil)
	finalBots := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots
	if len(finalBots) != 1 || finalBots[0].ID != botIDs[0] {
		t.Fatalf("expected strictly 1 Fairy bot after concurrent requests, got %+v", finalBots)
	}
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/bots/"+finalBots[0].ID, legacyToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("legacy default Fairy must not be deletable, got %d", resp.StatusCode)
	}
}

func TestE2E_V18_AvatarHardening_CSP_Multipart413_AndLogoutCrossUserIsolation(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Register & approve Alice
	_, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "hardening-alice@fairy.test",
		Password: "AlicePassword123!",
		Nickname: "Alice",
	})
	aliceID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	env.doJSON(t, http.MethodPost, "/v1/admin/users/"+aliceID+"/approve", ownerAuth.AccessToken, nil)
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "hardening-alice@fairy.test",
		Password: "AlicePassword123!",
		DeviceID: "alice-dev",
		Platform: protocol.PlatformMacOS,
	})
	aliceAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// 1. Upload valid PNG -> GET /v1/me/avatar & /v1/users/{id}/avatar MUST include CSP sandbox + nosniff
	pngData := encodeTestPNG(t, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	resp, raw := doRawRequest(t, http.MethodPut, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "image/png", "", pngData)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload PNG failed: %d %s", resp.StatusCode, raw)
	}
	for _, endpoint := range []string{"/v1/me/avatar", "/v1/users/" + aliceID + "/avatar"} {
		r, _ := doRawRequest(t, http.MethodGet, env.server.URL+endpoint, aliceAuth.AccessToken, "", "", nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: %d", endpoint, r.StatusCode)
		}
		if r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s missing nosniff header", endpoint)
		}
		if csp := r.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "sandbox") {
			t.Fatalf("GET %s missing strict CSP sandbox header, got %q", endpoint, csp)
		}
	}

	// 2. Oversized (>2 MiB) multipart/form-data AND raw PUT must BOTH return 413 Request Entity Too Large
	oversized := bytes.Repeat([]byte{0x42}, protocol.MaxUserAvatarBytes+128*1024)
	resp, _ = doRawRequest(t, http.MethodPut, env.server.URL+"/v1/me/avatar", aliceAuth.AccessToken, "application/octet-stream", "", oversized)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized raw upload, got %d", resp.StatusCode)
	}
	resp, _ = doMultipartAvatarUpload(t, env.server.URL, http.MethodPost, "/v1/me/avatar", aliceAuth.AccessToken, "avatar", "big.png", "image/png", oversized)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized multipart upload, got %d", resp.StatusCode)
	}

	// 3. Cross-user logout isolation: Alice submitting Owner's refresh token to POST /v1/auth/logout
	// MUST NOT revoke Owner's session!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/logout", aliceAuth.AccessToken, protocol.LogoutRequest{
		RefreshToken: ownerAuth.RefreshToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice logout failed: %d %s", resp.StatusCode, raw)
	}
	// Owner's access & refresh tokens MUST still work!
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/auth/me", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner access token was revoked by alice's logout request! %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: ownerAuth.RefreshToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner refresh token was revoked by alice's logout request! %d %s", resp.StatusCode, raw)
	}
}

func TestE2E_V18_PendingUserForbiddenOnChangePasswordAndAvatarRoutes(t *testing.T) {
	env := newTestEnv(t)

	// Register user (remains pending — NOT approved)
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "pending-v18@fairy.test",
		Password: "PendingPassword123!",
		Nickname: "PendingUser",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register pending user failed: %d %s", resp.StatusCode, raw)
	}
	pendingID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID

	// Pending user can log in and call GET /v1/auth/me
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "pending-v18@fairy.test",
		Password: "PendingPassword123!",
		DeviceID: "pending-dev",
		Platform: protocol.PlatformMacOS,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pending login failed: %d %s", resp.StatusCode, raw)
	}
	pendingAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	resp, _ = env.doJSON(t, http.MethodGet, "/v1/auth/me", pendingAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pending user GET /v1/auth/me must remain 200, got %d", resp.StatusCode)
	}

	// Pending user MUST get 403 ACCOUNT_PENDING on change-password and all 5 avatar routes
	pngBytes := encodeTestPNG(t, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	checks := []struct {
		name   string
		status int
		body   []byte
	}{
		func() struct {
			name   string
			status int
			body   []byte
		} {
			r, b := env.doJSON(t, http.MethodPost, "/v1/auth/change-password", pendingAuth.AccessToken, protocol.ChangePasswordRequest{
				CurrentPassword: "PendingPassword123!",
				NewPassword:     "NewPendingPassword456!",
			})
			return struct {
				name   string
				status int
				body   []byte
			}{"POST /v1/auth/change-password", r.StatusCode, b}
		}(),
		func() struct {
			name   string
			status int
			body   []byte
		} {
			r, b := doRawRequest(t, http.MethodPut, env.server.URL+"/v1/me/avatar", pendingAuth.AccessToken, "image/png", "", pngBytes)
			return struct {
				name   string
				status int
				body   []byte
			}{"PUT /v1/me/avatar", r.StatusCode, b}
		}(),
		func() struct {
			name   string
			status int
			body   []byte
		} {
			r, b := doMultipartAvatarUpload(t, env.server.URL, http.MethodPost, "/v1/me/avatar", pendingAuth.AccessToken, "avatar", "a.png", "image/png", pngBytes)
			return struct {
				name   string
				status int
				body   []byte
			}{"POST /v1/me/avatar", r.StatusCode, b}
		}(),
		func() struct {
			name   string
			status int
			body   []byte
		} {
			r, b := doRawRequest(t, http.MethodGet, env.server.URL+"/v1/me/avatar", pendingAuth.AccessToken, "", "", nil)
			return struct {
				name   string
				status int
				body   []byte
			}{"GET /v1/me/avatar", r.StatusCode, b}
		}(),
		func() struct {
			name   string
			status int
			body   []byte
		} {
			r, b := env.doJSON(t, http.MethodDelete, "/v1/me/avatar", pendingAuth.AccessToken, nil)
			return struct {
				name   string
				status int
				body   []byte
			}{"DELETE /v1/me/avatar", r.StatusCode, b}
		}(),
		func() struct {
			name   string
			status int
			body   []byte
		} {
			r, b := doRawRequest(t, http.MethodGet, env.server.URL+"/v1/users/"+pendingID+"/avatar", pendingAuth.AccessToken, "", "", nil)
			return struct {
				name   string
				status int
				body   []byte
			}{"GET /v1/users/{id}/avatar", r.StatusCode, b}
		}(),
	}
	for _, c := range checks {
		if c.status != http.StatusForbidden || !strings.Contains(string(c.body), string(protocol.ErrAccountPending)) {
			t.Fatalf("%s for pending user: got status=%d body=%s, want 403 ACCOUNT_PENDING", c.name, c.status, c.body)
		}
	}
}

func TestE2E_V18_ChangePasswordDisconnectsOtherDeviceSSEKeepsCurrentDeviceSSE(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	_, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "sse-chpwd@fairy.test",
		Password: "OldPassword123!",
		Nickname: "SSECarol",
	})
	userID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	env.doJSON(t, http.MethodPost, "/v1/admin/users/"+userID+"/approve", ownerAuth.AccessToken, nil)

	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "sse-chpwd@fairy.test",
		Password: "OldPassword123!",
		DeviceID: "sse-dev-1",
		Platform: protocol.PlatformMacOS,
	})
	dev1 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "sse-chpwd@fairy.test",
		Password: "OldPassword123!",
		DeviceID: "sse-dev-2",
		Platform: protocol.PlatformWindows,
	})
	dev2 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Connect both Device 1 and Device 2 to /v1/sync/events
	connectSSE := func(token string) (<-chan protocol.UserEventEnvelope, <-chan struct{}, func()) {
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.server.URL+"/v1/sync/events", nil)
		if err != nil {
			t.Fatalf("new sse req: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("connect sse failed: resp=%v err=%v", resp, err)
		}
		evCh := make(chan protocol.UserEventEnvelope, 32)
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			defer resp.Body.Close()
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				line := sc.Text()
				if strings.HasPrefix(line, "data: ") {
					var e protocol.UserEventEnvelope
					if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e) == nil {
						evCh <- e
					}
				}
			}
		}()
		return evCh, doneCh, cancel
	}

	dev1Ev, dev1Done, cancel1 := connectSSE(dev1.AccessToken)
	defer cancel1()
	dev2Ev, dev2Done, cancel2 := connectSSE(dev2.AccessToken)
	defer cancel2()

	// Device 1 changes password -> Device 2 SSE must receive account_revoked AND close; Device 1 SSE must stay open!
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/change-password", dev1.AccessToken, protocol.ChangePasswordRequest{
		CurrentPassword: "OldPassword123!",
		NewPassword:     "NewPassword456!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("change-password failed: %d %s", resp.StatusCode, raw)
	}

	waitForUserEvent(t, dev2Ev, protocol.UserEventAccountRevoked)
	select {
	case <-dev2Done:
		// Expected: Device 2 SSE closed immediately after account_revoked
	case <-time.After(2 * time.Second):
		t.Fatal("expected Device 2 SSE stream to close after ChangePassword")
	}

	// Verify Device 1 SSE stayed open by triggering a subsequent user_updated event via avatar upload
	pngBytes := encodeTestPNG(t, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	resp, raw = doRawRequest(t, http.MethodPut, env.server.URL+"/v1/me/avatar", dev1.AccessToken, "image/png", "", pngBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dev1 upload avatar failed: %d %s", resp.StatusCode, raw)
	}
	ev := waitForUserEvent(t, dev1Ev, protocol.UserEventUserUpdated)
	if ev.Event != protocol.UserEventUserUpdated {
		t.Fatalf("expected Device 1 SSE to receive user_updated, got %+v", ev)
	}
	select {
	case <-dev1Done:
		t.Fatal("Device 1 SSE stream should NOT have closed on its own ChangePassword")
	default:
	}

	// Verify single-session logout disconnects ONLY that session's SSE stream
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "sse-chpwd@fairy.test",
		Password: "NewPassword456!",
		DeviceID: "sse-dev-3",
		Platform: protocol.PlatformLinux,
	})
	dev3 := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data
	dev3Ev, dev3Done, cancel3 := connectSSE(dev3.AccessToken)
	defer cancel3()

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/logout", dev3.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dev3 logout failed: %d %s", resp.StatusCode, raw)
	}
	waitForUserEvent(t, dev3Ev, protocol.UserEventAccountRevoked)
	select {
	case <-dev3Done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected Device 3 SSE stream to close after its own logout")
	}
	// Device 1 SSE is still alive
	select {
	case <-dev1Done:
		t.Fatal("Device 1 SSE should stay open after Device 3 logout")
	default:
	}
}
