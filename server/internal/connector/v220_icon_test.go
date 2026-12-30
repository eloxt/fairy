package connector

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func makeIconTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeIconTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 29, G: 132, B: 255, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeIconTestWebPVP8L() []byte {
	var buf bytes.Buffer
	chunkPayload := []byte{0x2F, 0x00, 0x00, 0x00, 0x00, 0x00}
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+len(chunkPayload)))
	buf.WriteString("WEBP")
	buf.WriteString("VP8L")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(chunkPayload)))
	buf.Write(chunkPayload)
	return buf.Bytes()
}

func makeIconTestGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, 4, 4), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

// makeOversizedDimPNG crafts a tiny PNG whose IHDR declares 5000x5000 (> 4096x4096).
func makeOversizedDimPNG() []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], 5000)
	binary.BigEndian.PutUint32(ihdr[4:8], 5000)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(ihdr)
	_ = binary.Write(&buf, binary.BigEndian, crc.Sum32())
	return buf.Bytes()
}

type iconTestEnv struct {
	server     *httptest.Server
	svc        *Service
	st         *store.MemoryStore
	adminUser  store.User
	normalUser store.User
	adminToken string
	userToken  string
}

func newIconTestEnv(t *testing.T) *iconTestEnv {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})

	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:      "unit-test-jwt-secret-key-32-bytes!",
		AccessTokenTTL: time.Hour,
	})
	svc := NewService(st, bus, cache, ServiceConfig{
		SecretKey:     "unit-test-secret-key-32-bytes-ok!",
		PublicBaseURL: "https://fairy.test.local",
	})

	adminUser, err := st.CreateUser(ctx, store.User{
		Email:        "admin@fairy.test",
		PasswordHash: "hash",
		Nickname:     "Admin",
		Role:         protocol.RoleAdmin,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	normalUser, err := st.CreateUser(ctx, store.User{
		Email:        "member@fairy.test",
		PasswordHash: "hash",
		Nickname:     "Member",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}

	adminTok, _, err := authSvc.Signer().SignAccessToken(adminUser.ID, adminUser.Role, adminUser.TokenVersion, time.Hour)
	if err != nil {
		t.Fatalf("sign admin token: %v", err)
	}
	userTok, _, err := authSvc.Signer().SignAccessToken(normalUser.ID, normalUser.Role, normalUser.TokenVersion, time.Hour)
	if err != nil {
		t.Fatalf("sign user token: %v", err)
	}

	mux := http.NewServeMux()
	NewHandler(svc, authSvc).RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return &iconTestEnv{
		server:     srv,
		svc:        svc,
		st:         st,
		adminUser:  adminUser,
		normalUser: normalUser,
		adminToken: adminTok,
		userToken:  userTok,
	}
}

func doIconReq(t *testing.T, method, url, token, contentType, ifNoneMatch string, body []byte) (*http.Response, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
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
		t.Fatalf("Do(%s %s): %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return resp, raw
}

func buildMultipartIcon(t *testing.T, fieldName, filename, partCT string, data []byte) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := make(textproto.MIMEHeader)
	hdr.Set("Content-Disposition", `form-data; name="`+fieldName+`"; filename="`+filename+`"`)
	if partCT != "" {
		hdr.Set("Content-Type", partCT)
	}
	part, err := mw.CreatePart(hdr)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("Write part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("Close multipart: %v", err)
	}
	return mw.FormDataContentType(), buf.Bytes()
}

func decodeAdminAppEnvelope(t *testing.T, raw []byte) (protocol.AdminOAuthConnectorAppDTO, map[string]any) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v (raw=%s)", err, string(raw))
	}
	var dto protocol.AdminOAuthConnectorAppDTO
	if err := json.Unmarshal(env.Data, &dto); err != nil {
		t.Fatalf("unmarshal AdminOAuthConnectorAppDTO: %v (data=%s)", err, string(env.Data))
	}
	var fields map[string]any
	if err := json.Unmarshal(env.Data, &fields); err != nil {
		t.Fatalf("unmarshal data map: %v", err)
	}
	return dto, fields
}

func TestV220_OAuthConnectorIcon_UploadGetDelete_FullMatrix(t *testing.T) {
	env := newIconTestEnv(t)

	// 1. Create OAuth app WITHOUT icon/color in JSON payload (V2.20 admin UI behavior).
	createPayload := []byte(`{"name":"Linear","description":"Project tracker","mcp_endpoint_url":"https://mcp.linear.app/mcp"}`)
	resp, raw := doIconReq(t, http.MethodPost, env.server.URL+"/v1/admin/oauth-apps", env.adminToken, "application/json", "", createPayload)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create oauth app status=%d body=%s", resp.StatusCode, string(raw))
	}
	created, createdMap := decodeAdminAppEnvelope(t, raw)
	// iOS non-optional backward compatibility check: non-empty icon and color MUST be serialized.
	if createdMap["icon"] != protocol.DefaultSceneIcon || createdMap["color"] != protocol.DefaultBotAvatarColor {
		t.Fatalf("expected default non-empty icon/color in JSON, got %s", string(raw))
	}
	if created.IconURL != "" || created.IconUpdatedAt != nil {
		t.Fatalf("expected empty icon_url/icon_updated_at on new app, got url=%q ts=%v", created.IconURL, created.IconUpdatedAt)
	}

	// 2. GET icon before upload returns 404; unauthenticated returns 401.
	resp, _ = doIconReq(t, http.MethodGet, env.server.URL+"/v1/connectors/oauth-apps/"+created.ID+"/icon", "", "", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated GET icon, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodGet, env.server.URL+"/v1/connectors/oauth-apps/"+created.ID+"/icon", env.userToken, "", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 before icon upload, got %d", resp.StatusCode)
	}

	pngBytes := makeIconTestPNG(t, 16, 16)
	jpegBytes := makeIconTestJPEG(t)
	webpBytes := makeIconTestWebPVP8L()

	// 3. Non-admin PUT / DELETE rejected with 403.
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.userToken, "image/png", "", pngBytes)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin PUT icon, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodDelete, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.userToken, "", "", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin DELETE icon, got %d", resp.StatusCode)
	}

	// 4. Non-existent app returns 404 on PUT and DELETE.
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/00000000-0000-0000-0000-000000000099/icon", env.adminToken, "image/png", "", pngBytes)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing app PUT icon, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodDelete, env.server.URL+"/v1/admin/oauth-apps/00000000-0000-0000-0000-000000000099/icon", env.adminToken, "", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing app DELETE icon, got %d", resp.StatusCode)
	}

	// 5. Reject unsafe / malformed payloads: SVG (even spoofed as image/png), GIF, HTML, malformed, >4096x4096, >2MiB.
	svgPayload := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	spoofCT, spoofBody := buildMultipartIcon(t, "file", "evil.png", "image/png", svgPayload)
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, spoofCT, "", spoofBody)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting spoofed SVG, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "image/svg+xml", "", svgPayload)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting raw SVG, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "image/gif", "", makeIconTestGIF(t))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting GIF, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "text/html", "", []byte("<html><body>xss</body></html>"))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting HTML, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "image/png", "", []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting malformed PNG, got %d", resp.StatusCode)
	}
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "image/png", "", makeOversizedDimPNG())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting >4096x4096 PNG, got %d", resp.StatusCode)
	}
	tooBig := make([]byte, protocol.MaxConnectorIconBytes+1)
	copy(tooBig, pngBytes)
	resp, _ = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "image/png", "", tooBig)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 rejecting >2MiB icon, got %d", resp.StatusCode)
	}

	// 6. Upload PNG via multipart field "file".
	mpCT, mpBody := buildMultipartIcon(t, "file", "linear.png", "application/octet-stream", pngBytes)
	resp, raw = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, mpCT, "", mpBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT multipart(file) PNG status=%d body=%s", resp.StatusCode, string(raw))
	}
	dtoPNG, mapPNG := decodeAdminAppEnvelope(t, raw)
	expectedPrefix := "/v1/connectors/oauth-apps/" + created.ID + "/icon?v="
	if !strings.HasPrefix(dtoPNG.IconURL, expectedPrefix) || dtoPNG.IconUpdatedAt == nil {
		t.Fatalf("expected versioned icon_url and icon_updated_at, got url=%q ts=%v", dtoPNG.IconURL, dtoPNG.IconUpdatedAt)
	}
	if mapPNG["icon"] != protocol.DefaultSceneIcon || mapPNG["color"] != protocol.DefaultBotAvatarColor {
		t.Fatalf("expected non-empty icon/color preserved after upload: %s", string(raw))
	}

	// 7. GET icon as ordinary logged-in user: verify bytes, headers, and If-None-Match -> 304.
	resp, gotBody := doIconReq(t, http.MethodGet, env.server.URL+dtoPNG.IconURL, env.userToken, "", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET PNG icon status=%d", resp.StatusCode)
	}
	if !bytes.Equal(gotBody, pngBytes) {
		t.Fatalf("GET PNG icon body mismatch: got %d bytes, want %d", len(gotBody), len(pngBytes))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if nosniff := resp.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "private, max-age=60" {
		t.Fatalf("Cache-Control = %q, want private, max-age=60", cc)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("expected non-empty ETag header")
	}

	resp304, body304 := doIconReq(t, http.MethodGet, env.server.URL+dtoPNG.IconURL, env.userToken, "", etag, nil)
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified on matching If-None-Match, got %d", resp304.StatusCode)
	}
	if len(body304) != 0 {
		t.Fatalf("expected empty body on 304, got %d bytes", len(body304))
	}
	if resp304.Header.Get("ETag") != etag || resp304.Header.Get("Cache-Control") != "private, max-age=60" {
		t.Fatalf("unexpected 304 headers: etag=%q cc=%q", resp304.Header.Get("ETag"), resp304.Header.Get("Cache-Control"))
	}

	// 8. Replace with JPEG via multipart field "icon": version query param MUST advance.
	mpCT2, mpBody2 := buildMultipartIcon(t, "icon", "linear.jpg", "image/jpeg", jpegBytes)
	resp, raw = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, mpCT2, "", mpBody2)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT multipart(icon) JPEG status=%d body=%s", resp.StatusCode, string(raw))
	}
	dtoJPEG, _ := decodeAdminAppEnvelope(t, raw)
	if dtoJPEG.IconURL == "" || dtoJPEG.IconURL == dtoPNG.IconURL {
		t.Fatalf("expected icon_url version to advance on replace: old=%q new=%q", dtoPNG.IconURL, dtoJPEG.IconURL)
	}
	resp, gotJPEG := doIconReq(t, http.MethodGet, env.server.URL+dtoJPEG.IconURL, env.userToken, "", "", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" || !bytes.Equal(gotJPEG, jpegBytes) {
		t.Fatalf("GET JPEG mismatch: status=%d ct=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(gotJPEG))
	}

	// 9. Replace with WebP via raw binary body.
	resp, raw = doIconReq(t, http.MethodPut, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "application/octet-stream", "", webpBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT raw WebP status=%d body=%s", resp.StatusCode, string(raw))
	}
	dtoWebP, _ := decodeAdminAppEnvelope(t, raw)
	if dtoWebP.IconURL == "" || dtoWebP.IconURL == dtoJPEG.IconURL {
		t.Fatalf("expected icon_url version to advance on WebP replace: old=%q new=%q", dtoJPEG.IconURL, dtoWebP.IconURL)
	}
	resp, gotWebP := doIconReq(t, http.MethodGet, env.server.URL+dtoWebP.IconURL, env.userToken, "", "", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/webp" || !bytes.Equal(gotWebP, webpBytes) {
		t.Fatalf("GET WebP mismatch: status=%d ct=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(gotWebP))
	}

	// 10. User Connections Overview returns non-empty icon/color AND versioned icon_url/icon_updated_at.
	resp, raw = doIconReq(t, http.MethodGet, env.server.URL+"/v1/connectors", env.userToken, "", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/connectors status=%d body=%s", resp.StatusCode, string(raw))
	}
	var ovEnv struct {
		Data struct {
			OAuthConnectors []json.RawMessage `json:"oauth_connectors"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &ovEnv); err != nil || len(ovEnv.Data.OAuthConnectors) != 1 {
		t.Fatalf("unexpected overview payload: err=%v body=%s", err, string(raw))
	}
	var ovItem map[string]any
	if err := json.Unmarshal(ovEnv.Data.OAuthConnectors[0], &ovItem); err != nil {
		t.Fatalf("unmarshal overview item: %v", err)
	}
	if ovItem["icon"] != protocol.DefaultSceneIcon || ovItem["color"] != protocol.DefaultBotAvatarColor || ovItem["icon_url"] != dtoWebP.IconURL || ovItem["icon_updated_at"] == nil {
		t.Fatalf("unexpected UserOAuthConnectorItemDTO JSON: %s", string(ovEnv.Data.OAuthConnectors[0]))
	}

	// 11. DELETE icon is idempotent, clears icon_url & icon_updated_at, and preserves non-empty icon/color.
	for attempt := 1; attempt <= 2; attempt++ {
		resp, raw = doIconReq(t, http.MethodDelete, env.server.URL+"/v1/admin/oauth-apps/"+created.ID+"/icon", env.adminToken, "", "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("DELETE icon attempt %d status=%d body=%s", attempt, resp.StatusCode, string(raw))
		}
		deletedDTO, deletedMap := decodeAdminAppEnvelope(t, raw)
		if deletedDTO.IconURL != "" || deletedDTO.IconUpdatedAt != nil {
			t.Fatalf("attempt %d expected empty icon_url/icon_updated_at, got url=%q ts=%v", attempt, deletedDTO.IconURL, deletedDTO.IconUpdatedAt)
		}
		if _, hasURL := deletedMap["icon_url"]; hasURL {
			t.Fatalf("attempt %d expected icon_url omitted from JSON when cleared: %s", attempt, string(raw))
		}
		if deletedMap["icon"] != protocol.DefaultSceneIcon || deletedMap["color"] != protocol.DefaultBotAvatarColor {
			t.Fatalf("attempt %d expected non-empty icon/color after delete: %s", attempt, string(raw))
		}
	}
	resp, _ = doIconReq(t, http.MethodGet, env.server.URL+"/v1/connectors/oauth-apps/"+created.ID+"/icon", env.userToken, "", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after icon deletion, got %d", resp.StatusCode)
	}
}

func TestV220_OAuthAppUpdate_PreservesExistingIconColorAndIconURL(t *testing.T) {
	ctx := context.Background()
	svc, _, _, _ := newTestConnectorService(t, nil)

	// Legacy client creates an app with explicit icon/color.
	created, err := svc.CreateAdminOAuthApp(ctx, "admin-1", protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "GitHub",
		Icon:           "terminal",
		Color:          "violet",
		MCPEndpointURL: "https://api.githubcopilot.com/mcp/",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	if created.Icon != "terminal" || created.Color != "violet" {
		t.Fatalf("expected explicit icon/color preserved on create, got %q/%q", created.Icon, created.Color)
	}

	// Upload a custom icon.
	withIcon, err := svc.UploadAdminOAuthAppIcon(ctx, created.ID, makeIconTestPNG(t, 8, 8))
	if err != nil {
		t.Fatalf("UploadAdminOAuthAppIcon: %v", err)
	}
	if withIcon.IconURL == "" || withIcon.IconUpdatedAt == nil {
		t.Fatalf("expected non-empty IconURL after upload")
	}

	// New V2.20 admin form updates the app WITHOUT sending icon/color fields.
	updated, err := svc.UpdateAdminOAuthApp(ctx, "admin-1", created.ID, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "GitHub Enterprise",
		Description:    "Code hosting",
		MCPEndpointURL: "https://api.githubcopilot.com/mcp/",
	})
	if err != nil {
		t.Fatalf("UpdateAdminOAuthApp: %v", err)
	}
	if updated.Icon != "terminal" || updated.Color != "violet" {
		t.Fatalf("expected existing icon/color preserved on update when omitted, got %q/%q", updated.Icon, updated.Color)
	}
	if updated.IconURL != withIcon.IconURL {
		t.Fatalf("expected uploaded IconURL preserved across metadata update, got %q want %q", updated.IconURL, withIcon.IconURL)
	}
}

func TestV220_ApprovalUIMeta_AndBotConnectors_IncludeConnectorIconURL(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	user, bot := seedActiveUserAndBot(t, st, "v220-approval-icon@fairy.test")

	app, err := svc.CreateAdminOAuthApp(ctx, "admin-1", protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "Notion",
		Icon:           "book",
		Color:          "amber",
		MCPEndpointURL: "https://mcp.notion.com/mcp",
	})
	if err != nil {
		t.Fatalf("CreateAdminOAuthApp: %v", err)
	}
	withIcon, err := svc.UploadAdminOAuthAppIcon(ctx, app.ID, makeIconTestPNG(t, 12, 12))
	if err != nil {
		t.Fatalf("UploadAdminOAuthAppIcon: %v", err)
	}

	readOnlyFalse := false
	_, err = st.UpsertUserOAuthConnection(ctx, store.UserOAuthConnection{
		UserID:       user.ID,
		AppID:        app.ID,
		Status:       protocol.OAuthStatusConnected,
		AccountLabel: "alice@notion.so",
		DiscoveredTools: []protocol.MCPToolMeta{
			{
				Name:        "create_page",
				Description: "Create a Notion page",
				Annotations: &protocol.MCPToolAnnotations{ReadOnlyHint: &readOnlyFalse},
			},
		},
		ToolCount: 1,
	})
	if err != nil {
		t.Fatalf("UpsertUserOAuthConnection: %v", err)
	}

	// 1. BotConnectorsResponse exposes icon_url & icon_updated_at along with non-empty icon/color.
	botConns, err := svc.ListBotConnectors(ctx, user.ID, bot.ID)
	if err != nil {
		t.Fatalf("ListBotConnectors: %v", err)
	}
	if len(botConns.Connectors) != 1 {
		t.Fatalf("expected 1 bot connector, got %d", len(botConns.Connectors))
	}
	bc := botConns.Connectors[0]
	if bc.Icon != "book" || bc.Color != "amber" || bc.IconURL != withIcon.IconURL || bc.IconUpdatedAt == nil {
		t.Fatalf("unexpected BotConnectorItemDTO: %+v", bc)
	}

	// 2. ExternalToolProvider.InspectTool includes connector_icon_url & connector_app_id in UIMeta.
	provider := svc.NewToolProvider()
	safeToolName := mcpclient.SafeOAuthToolName(app.ID, "create_page")
	insp := provider.InspectTool(ctx, agent.ExecutionContext{
		UserID: user.ID,
		BotID:  bot.ID,
	}, llm.ToolCall{
		ID:        "tc-1",
		Name:      safeToolName,
		Arguments: json.RawMessage(`{"title":"Roadmap"}`),
	})
	if !insp.Found || !insp.RequiresApproval {
		t.Fatalf("expected write tool inspection requiring approval, got %+v", insp)
	}
	if insp.UIMeta["connector_icon"] != "book" ||
		insp.UIMeta["connector_color"] != "amber" ||
		insp.UIMeta["connector_icon_url"] != withIcon.IconURL ||
		insp.UIMeta["connector_app_id"] != app.ID {
		t.Fatalf("unexpected InspectTool UIMeta: %+v", insp.UIMeta)
	}

	// 3. ToolApproval.ToDTO propagates connector_icon_url to ConnectorIconURL and UIMeta.
	apDTO := (store.ToolApproval{
		ID:           "ap-v220",
		SourceKey:    insp.SourceKey,
		ServiceLabel: insp.ServiceLabel,
		ToolName:     safeToolName,
		UIMeta:       insp.UIMeta,
	}).ToDTO()
	if apDTO.Icon != "book" || apDTO.Color != "amber" || apDTO.ConnectorIconURL != withIcon.IconURL {
		t.Fatalf("unexpected ToolApprovalDTO: %+v", apDTO)
	}
}
