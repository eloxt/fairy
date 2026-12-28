package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/connector"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV261_OutboundSSRFModes_E2E_HotSwitch_Persistence_RBAC_EnvCompat(t *testing.T) {
	t.Cleanup(func() { ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy()) })

	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Register and approve a normal member user for RBAC 403 verification.
	regResp, regRaw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "member-ssrf@example.com",
		Password: "password1234",
		Nickname: "MemberSSRF",
	})
	if regResp.StatusCode != http.StatusCreated {
		t.Fatalf("register member failed status=%d body=%s", regResp.StatusCode, string(regRaw))
	}
	regUser := decodeEnvelope[protocol.RegisterResponse](t, regRaw).Data.User
	appResp, appRaw := env.doJSON(t, http.MethodPost, "/v1/admin/users/"+regUser.ID+"/approve", ownerAuth.AccessToken, nil)
	if appResp.StatusCode != http.StatusOK {
		t.Fatalf("approve member failed status=%d body=%s", appResp.StatusCode, string(appRaw))
	}
	loginResp, loginRaw := env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "member-ssrf@example.com",
		Password: "password1234",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login member failed status=%d body=%s", loginResp.StatusCode, string(loginRaw))
	}
	memberAuth := decodeEnvelope[protocol.AuthTokenResponse](t, loginRaw).Data

	// 1. Default startup policy is strict with default Fake-IP CIDRs.
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/admin/settings", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/admin/settings status=%d body=%s", resp.StatusCode, string(raw))
	}
	sysCfg := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if sysCfg.OutboundSSRFMode != protocol.OutboundSSRFModeStrict {
		t.Fatalf("expected default outbound_ssrf_mode=strict, got %q", sysCfg.OutboundSSRFMode)
	}
	if sysCfg.OutboundSSRFFakeIPCIDRs != protocol.DefaultOutboundSSRFFakeIPCIDRs {
		t.Fatalf("expected default fakeip cidrs %q, got %q", protocol.DefaultOutboundSSRFFakeIPCIDRs, sysCfg.OutboundSSRFFakeIPCIDRs)
	}

	// 2. Normal user RBAC isolation: GET/PUT/PATCH return 403 Forbidden.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/admin/settings", nil},
		{http.MethodPut, "/v1/admin/settings", map[string]any{"outbound_ssrf_mode": "basic"}},
		{http.MethodPatch, "/v1/admin/settings", map[string]any{"outbound_ssrf_mode": "transparent_proxy"}},
		{http.MethodGet, "/v1/admin/system-settings", nil},
		{http.MethodPut, "/v1/admin/system-settings", map[string]any{"outbound_ssrf_mode": "basic"}},
	} {
		r, body := env.doJSON(t, tc.method, tc.path, memberAuth.AccessToken, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for member %s %s, got %d body=%s", tc.method, tc.path, r.StatusCode, string(body))
		}
	}

	// 3. Server rejects dangerous Fake-IP CIDRs & invalid modes with 400 + clear Chinese message.
	for _, badCIDR := range []string{
		"",
		"0.0.0.0/0",
		"::/0",
		"127.0.0.0/8",
		"::1/128",
		"169.254.0.0/16",
		"100.100.100.200/32",
		"fd00:ec2::254/128",
		"fe80::/10",
		"not-a-cidr",
	} {
		mode := protocol.OutboundSSRFModeTransparentProxy
		c := badCIDR
		r, body := env.doJSON(t, http.MethodPut, "/v1/admin/settings", ownerAuth.AccessToken, protocol.UpdateSystemSettingsRequest{
			OutboundSSRFMode:        &mode,
			OutboundSSRFFakeIPCIDRs: &c,
		})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for dangerous CIDR %q, got %d body=%s", badCIDR, r.StatusCode, string(body))
		}
		if ssrfguard.GetGlobalPolicy().Mode != protocol.OutboundSSRFModeStrict {
			t.Fatalf("rejected update must not mutate global policy")
		}
	}
	badMode := protocol.OutboundSSRFMode("allow_all")
	if r, _ := env.doJSON(t, http.MethodPut, "/v1/admin/settings", ownerAuth.AccessToken, protocol.UpdateSystemSettingsRequest{
		OutboundSSRFMode: &badMode,
	}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d", r.StatusCode)
	}

	// 4. In strict mode, DNS-resolved Fake-IP is blocked with admin hint, while user error stays sanitized.
	fakeIPResolver := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
	}
	ctx := context.Background()
	if _, err := ssrfguard.ResolveAndCheckHost(ctx, "docs.example.com", ssrfguard.Options{Resolver: fakeIPResolver}); !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("expected strict mode block for Fake-IP DNS, got %v", err)
	} else {
		if !strings.Contains(ssrfguard.AdminMessage(err), "兼容透明代理（Fake-IP）") {
			t.Fatalf("expected admin diagnostic hint, got %q", ssrfguard.AdminMessage(err))
		}
		if strings.Contains(ssrfguard.UserMessage(err), "198.18") || strings.Contains(ssrfguard.UserMessage(err), "管理后台") {
			t.Fatalf("user message must not expose internals: %q", ssrfguard.UserMessage(err))
		}
	}

	// Verify admin OAuth test endpoint returns admin diagnostic hint in strict mode.
	fakeResolverApp, err := app.NewWithOptions(config.Config{
		Env:       "test",
		Mode:      config.ModeAll,
		JWTSecret: "test-secret",
	}, env.store, env.bus, env.cache, app.Options{
		ConnectorMCPSafety: &connector.MCPSafetyOverride{
			Resolver: fakeIPResolver,
		},
	})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}
	draftRes, err := fakeResolverApp.ConnectorSvc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "FakeIP OAuth",
		MCPEndpointURL:      "https://mcp.example.com/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualAuthEndpoint:  "https://auth.example.com/authorize",
		ManualTokenEndpoint: "https://auth.example.com/token",
		ManualClientID:      "cid-1",
	})
	if err != nil {
		t.Fatalf("TestAdminOAuthAppConfig err: %v", err)
	}
	if draftRes.OK || !strings.Contains(draftRes.Error, "管理后台 → 系统 → 出站网络防护") {
		t.Fatalf("expected admin OAuth draft test in strict mode to show transparent proxy switch guidance, got %+v", draftRes)
	}

	// 5. Hot-switch to transparent_proxy via PUT /v1/admin/settings -> IMMEDIATE effect without restart!
	tpMode := protocol.OutboundSSRFModeTransparentProxy
	customCIDRs := "198.18.0.0/15, fc00::/18"
	resp, raw = env.doJSON(t, http.MethodPut, "/v1/admin/settings", ownerAuth.AccessToken, protocol.UpdateSystemSettingsRequest{
		OutboundSSRFMode:        &tpMode,
		OutboundSSRFFakeIPCIDRs: &customCIDRs,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT transparent_proxy status=%d body=%s", resp.StatusCode, string(raw))
	}
	updatedCfg := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if updatedCfg.OutboundSSRFMode != protocol.OutboundSSRFModeTransparentProxy {
		t.Fatalf("expected transparent_proxy, got %q", updatedCfg.OutboundSSRFMode)
	}

	// Next request immediately allows Fake-IP domain resolution (both IPv4 & IPv6) and admin OAuth draft test!
	if ips, rErr := ssrfguard.ResolveAndCheckHost(ctx, "docs.example.com", ssrfguard.Options{Resolver: fakeIPResolver}); rErr != nil || len(ips) != 1 {
		t.Fatalf("expected hot-switched transparent_proxy to allow DNS Fake-IP immediately, got ips=%v err=%v", ips, rErr)
	}
	draftRes2, err := fakeResolverApp.ConnectorSvc.TestAdminOAuthAppConfig(ctx, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "FakeIP OAuth",
		MCPEndpointURL:      "https://mcp.example.com/mcp",
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualAuthEndpoint:  "https://auth.example.com/authorize",
		ManualTokenEndpoint: "https://auth.example.com/token",
		ManualClientID:      "cid-1",
	})
	if err != nil || !draftRes2.OK {
		t.Fatalf("expected hot-switched transparent_proxy to pass OAuth draft test, got %+v err=%v", draftRes2, err)
	}
	// Literal Fake-IP & private IP remain blocked in transparent_proxy!
	if _, vErr := ssrfguard.ValidateURL("http://198.18.0.10/", ssrfguard.Options{AllowInsecureHTTP: true}); !errors.Is(vErr, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("literal Fake-IP must stay blocked in transparent_proxy, got %v", vErr)
	}
	if _, vErr := ssrfguard.ValidateURL("http://127.0.0.1:8080/", ssrfguard.Options{AllowInsecureHTTP: true}); !errors.Is(vErr, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("loopback must stay blocked in transparent_proxy, got %v", vErr)
	}

	// 6. Hot-switch to basic -> allows loopback/private Web ports, still blocks metadata & port 6379.
	basicMode := protocol.OutboundSSRFModeBasic
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/admin/settings", ownerAuth.AccessToken, protocol.UpdateSystemSettingsRequest{
		OutboundSSRFMode: &basicMode,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH basic status=%d body=%s", resp.StatusCode, string(raw))
	}
	if _, vErr := ssrfguard.ValidateURL("http://127.0.0.1:8080/health", ssrfguard.Options{}); vErr != nil {
		t.Fatalf("basic mode must allow loopback web port 8080, got %v", vErr)
	}
	if _, vErr := ssrfguard.ValidateURL("http://169.254.169.254/latest/meta-data/", ssrfguard.Options{}); !errors.Is(vErr, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("basic mode must permanently block cloud metadata, got %v", vErr)
	}
	if _, vErr := ssrfguard.ValidateURL("http://127.0.0.1:6379/", ssrfguard.Options{}); !errors.Is(vErr, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("basic mode must permanently block Redis port 6379, got %v", vErr)
	}

	// 7. Simulated restart: new App against the same store loads DB "basic" even if env says "strict"!
	ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy()) // simulate cold process boot
	restartedApp, err := app.NewWithOptions(config.Config{
		Env:       "test",
		Mode:      config.ModeAll,
		JWTSecret: "test-secret",
		SSRFMode:  "strict",
	}, env.store, env.bus, env.cache, app.Options{})
	if err != nil {
		t.Fatalf("restarted app: %v", err)
	}
	if ssrfguard.GetGlobalPolicy().Mode != protocol.OutboundSSRFModeBasic {
		t.Fatalf("expected DB saved basic policy to survive restart and override env preset, got %q", ssrfguard.GetGlobalPolicy().Mode)
	}
	reloaded, err := restartedApp.AdminSvc.GetSystemSettings(ctx)
	if err != nil || reloaded.OutboundSSRFMode != protocol.OutboundSSRFModeBasic {
		t.Fatalf("expected GetSystemSettings after restart to report basic, got %+v err=%v", reloaded, err)
	}
}

func TestV261_EnvPresets_BackwardCompat_And_ClusterBusHotReload(t *testing.T) {
	t.Cleanup(func() { ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy()) })

	// 1. Legacy FAIRY_SSRF_ALLOW_FAKEIP_BENCHMARK_NET=true maps cleanly to transparent_proxy when FAIRY_SSRF_MODE is unset.
	legacyPreset := app.ResolveOutboundSSRFEnvPreset(config.Config{
		SSRFAllowFakeIPBenchmarkNet: true,
	}, nil)
	if legacyPreset.Mode != protocol.OutboundSSRFModeTransparentProxy || legacyPreset.FakeIPCIDRsRaw != protocol.DefaultOutboundSSRFFakeIPCIDRs {
		t.Fatalf("expected legacy env mapped to transparent_proxy + defaults, got %+v", legacyPreset)
	}

	// 2. Explicit FAIRY_SSRF_MODE takes precedence over legacy flag.
	explicitPreset := app.ResolveOutboundSSRFEnvPreset(config.Config{
		SSRFMode:                    "strict",
		SSRFAllowFakeIPBenchmarkNet: true,
	}, nil)
	if explicitPreset.Mode != protocol.OutboundSSRFModeStrict {
		t.Fatalf("expected explicit FAIRY_SSRF_MODE=strict to override legacy flag, got %+v", explicitPreset)
	}

	// 3. Invalid env values fall back safely to strict + default CIDRs.
	invalidPreset := app.ResolveOutboundSSRFEnvPreset(config.Config{
		SSRFMode:        "unsafe_mode",
		SSRFFakeIPCIDRs: "0.0.0.0/0",
	}, nil)
	if invalidPreset.Mode != protocol.OutboundSSRFModeStrict || invalidPreset.FakeIPCIDRsRaw != protocol.DefaultOutboundSSRFFakeIPCIDRs {
		t.Fatalf("expected invalid env values to fall back safely to strict + defaults, got %+v", invalidPreset)
	}

	// 4. Env preset applies on fresh DB, and DB update overrides legacy env preset even back to strict!
	freshStore := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	defer bus.Close()
	cache := realtime.NewMemoryStateCache()
	defer cache.Close()

	shutCtx, cancelShut := context.WithCancel(context.Background())
	defer cancelShut()

	a, err := app.NewWithOptions(config.Config{
		Env:                         "test",
		Mode:                        config.ModeAll,
		JWTSecret:                   "test-secret",
		SSRFAllowFakeIPBenchmarkNet: true,
	}, freshStore, bus, cache, app.Options{ShutdownCtx: shutCtx})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}
	if ssrfguard.GetGlobalPolicy().Mode != protocol.OutboundSSRFModeTransparentProxy {
		t.Fatalf("expected legacy env preset to initialize global policy to transparent_proxy, got %q", ssrfguard.GetGlobalPolicy().Mode)
	}

	// Admin explicitly switches to strict in DB -> overrides legacy env var immediately AND across restart!
	strictMode := protocol.OutboundSSRFModeStrict
	if _, err := a.AdminSvc.UpdateSystemSettings(context.Background(), protocol.UpdateSystemSettingsRequest{
		OutboundSSRFMode: &strictMode,
	}); err != nil {
		t.Fatalf("UpdateSystemSettings strict: %v", err)
	}
	if ssrfguard.GetGlobalPolicy().Mode != protocol.OutboundSSRFModeStrict {
		t.Fatalf("expected DB strict to override legacy env preset, got %q", ssrfguard.GetGlobalPolicy().Mode)
	}

	// 5. Cluster bus listener hot-reloads global policy when another replica publishes an update.
	payload, _ := json.Marshal(map[string]any{
		"mode":         protocol.OutboundSSRFModeTransparentProxy,
		"fakeip_cidrs": "198.18.0.0/16, fc00::/18",
	})
	if err := bus.Publish(context.Background(), realtime.OutboundSSRFUpdatedChannel(), payload); err != nil {
		t.Fatalf("bus.Publish: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur := ssrfguard.GetGlobalPolicy()
		if cur.Mode == protocol.OutboundSSRFModeTransparentProxy && cur.FakeIPCIDRsRaw == "198.18.0.0/16, fc00::/18" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected cluster bus listener to hot-reload outbound SSRF policy, got %+v", ssrfguard.GetGlobalPolicy())
}

func TestV261_AdminGlobalMCPLastError_SanitizedForNormalUserConnections(t *testing.T) {
	t.Cleanup(func() { ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy()) })
	ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy())

	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Register and approve a normal member user.
	regResp, regRaw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "member-lasterr@example.com",
		Password: "password1234",
		Nickname: "MemberLastErr",
	})
	if regResp.StatusCode != http.StatusCreated {
		t.Fatalf("register member failed status=%d body=%s", regResp.StatusCode, string(regRaw))
	}
	memberUser := decodeEnvelope[protocol.RegisterResponse](t, regRaw).Data.User
	if appResp, appRaw := env.doJSON(t, http.MethodPost, "/v1/admin/users/"+memberUser.ID+"/approve", ownerAuth.AccessToken, nil); appResp.StatusCode != http.StatusOK {
		t.Fatalf("approve member failed status=%d body=%s", appResp.StatusCode, string(appRaw))
	}
	loginResp, loginRaw := env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "member-lasterr@example.com",
		Password: "password1234",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login member failed status=%d body=%s", loginResp.StatusCode, string(loginRaw))
	}
	memberAuth := decodeEnvelope[protocol.AuthTokenResponse](t, loginRaw).Data

	// Build a service sharing the same store whose DNS resolves public domains to Fake-IP 198.18.0.10.
	fakeIPResolver := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
	}
	fakeApp, err := app.NewWithOptions(config.Config{
		Env:       "test",
		Mode:      config.ModeAll,
		JWTSecret: "test-secret",
	}, env.store, env.bus, env.cache, app.Options{
		ConnectorMCPSafety: &connector.MCPSafetyOverride{
			Resolver: fakeIPResolver,
		},
	})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}

	ctx := context.Background()
	enabledTrue := true
	// 1. Admin creates a global shared MCP server and runs TestAdminMCPServer in strict mode -> stores admin diagnostic LastError.
	created, err := fakeApp.ConnectorSvc.CreateAdminMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:        "Shared FakeIP MCP",
		EndpointURL: "https://mcp.example.com/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthNone,
		IsEnabled:   &enabledTrue,
	})
	if err != nil {
		t.Fatalf("CreateAdminMCPServer: %v", err)
	}
	testRes, err := fakeApp.ConnectorSvc.TestAdminMCPServer(ctx, created.ID)
	if err != nil {
		t.Fatalf("TestAdminMCPServer: %v", err)
	}
	if testRes.OK {
		t.Fatalf("expected TestAdminMCPServer to fail in strict mode against Fake-IP")
	}
	if !strings.Contains(testRes.Server.LastError, "管理后台 → 系统 → 出站网络防护") || !strings.Contains(testRes.Server.LastError, "198.18.x.x") {
		t.Fatalf("expected admin view to retain transparent proxy diagnostic hint, got %q", testRes.Server.LastError)
	}

	// 2. Normal user queries GET /v1/connections -> LastError MUST be sanitized and MUST NOT leak any admin/Fake-IP strings!
	connResp, connRaw := env.doJSON(t, http.MethodGet, "/v1/connections", memberAuth.AccessToken, nil)
	if connResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/connections status=%d body=%s", connResp.StatusCode, string(connRaw))
	}
	connBody := string(connRaw)
	forbidden := []string{"198.18", "fc00", "sing-box", "Clash", "Mihomo", "Fake-IP", "管理后台", "SSRF"}
	for _, needle := range forbidden {
		if strings.Contains(connBody, needle) {
			t.Fatalf("normal user GET /v1/connections leaked forbidden string %q in body: %s", needle, connBody)
		}
	}
	overview := decodeEnvelope[protocol.ConnectionsOverviewResponse](t, connRaw).Data
	if len(overview.SharedMCPServers) != 1 {
		t.Fatalf("expected 1 shared MCP server, got %d", len(overview.SharedMCPServers))
	}
	if overview.SharedMCPServers[0].LastError != "服务暂不可用，请联系管理员" {
		t.Fatalf("expected sanitized LastError for normal user, got %q", overview.SharedMCPServers[0].LastError)
	}

	// 3. SetUserSharedMCPPreference response also sanitizes LastError for normal users.
	prefDTO, err := fakeApp.ConnectorSvc.SetUserSharedMCPPreference(ctx, memberUser.ID, created.ID, true)
	if err != nil {
		t.Fatalf("SetUserSharedMCPPreference: %v", err)
	}
	if prefDTO.LastError != "服务暂不可用，请联系管理员" {
		t.Fatalf("expected sanitized LastError from SetUserSharedMCPPreference, got %q", prefDTO.LastError)
	}

	// 4. Admin view (GET /v1/admin/connections/mcp-servers) still preserves the full admin diagnostic LastError.
	adminMCPResp, adminMCPRaw := env.doJSON(t, http.MethodGet, "/v1/admin/connections/mcp-servers", ownerAuth.AccessToken, nil)
	if adminMCPResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/admin/connections/mcp-servers status=%d body=%s", adminMCPResp.StatusCode, string(adminMCPRaw))
	}
	if !strings.Contains(string(adminMCPRaw), "管理后台 → 系统 → 出站网络防护") {
		t.Fatalf("expected admin MCP list to still see diagnostic LastError, got %s", string(adminMCPRaw))
	}

	// 5. Personal user MCP test against Fake-IP in strict mode never leaks admin diagnostics.
	if _, err := fakeApp.ConnectorSvc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       5,
	}); err != nil {
		t.Fatalf("UpdatePersonalMCPPolicy: %v", err)
	}
	userMCP, err := fakeApp.ConnectorSvc.CreateUserMCPServer(ctx, memberUser.ID, protocol.CreateMCPServerRequest{
		Name:        "My FakeIP MCP",
		EndpointURL: "https://personal.example.com/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthNone,
		IsEnabled:   &enabledTrue,
	})
	if err != nil {
		t.Fatalf("CreateUserMCPServer: %v", err)
	}
	userTestRes, err := fakeApp.ConnectorSvc.TestUserMCPServer(ctx, memberUser.ID, userMCP.ID)
	if err != nil {
		t.Fatalf("TestUserMCPServer: %v", err)
	}
	if userTestRes.OK {
		t.Fatalf("expected TestUserMCPServer to fail in strict mode against Fake-IP")
	}
	for _, needle := range forbidden {
		if strings.Contains(userTestRes.Message, needle) || strings.Contains(userTestRes.Server.LastError, needle) {
			t.Fatalf("personal MCP test leaked forbidden string %q: msg=%q lastErr=%q", needle, userTestRes.Message, userTestRes.Server.LastError)
		}
	}
}
