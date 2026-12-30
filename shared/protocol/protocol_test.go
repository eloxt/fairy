package protocol

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestCalculateCostUSDMicros_ExactIntegerMath(t *testing.T) {
	// Claude Sonnet pricing: $3/1M in, $3.75/1M cache write, $0.30/1M cache read, $15/1M out
	got := CalculateCostUSDMicros(
		1000, 2000, 10000, 500,
		3_000_000, 3_750_000, 300_000, 15_000_000,
	)
	const want int64 = 21_000 // $0.021000
	if got != want {
		t.Fatalf("CalculateCostUSDMicros() = %d, want %d", got, want)
	}

	// Half-up rounding check: 1 token at $0.50/1M => 500_000 / 1_000_000 = 0.5 => rounds to 1 micro
	got = CalculateCostUSDMicros(1, 0, 0, 0, 500_000, 0, 0, 0)
	if got != 1 {
		t.Fatalf("half-up rounding got %d, want 1", got)
	}

	// Large volume overflow safety check: 10B tokens at $15/1M = $150,000 = 150_000_000_000 micros
	got = CalculateCostUSDMicros(0, 0, 0, 10_000_000_000, 0, 0, 0, 15_000_000)
	if got != 150_000_000_000 {
		t.Fatalf("large volume got %d, want 150000000000", got)
	}
}

func TestCalculateCacheHitRate(t *testing.T) {
	if r := CalculateCacheHitRate(0, 0, 0); r != 0 {
		t.Fatalf("zero tokens hit rate = %v, want 0", r)
	}
	r := CalculateCacheHitRate(1000, 1000, 8000)
	if math.Abs(r-0.8) > 1e-9 {
		t.Fatalf("hit rate = %v, want 0.8", r)
	}
}

func TestSSEAndSyncSerialization(t *testing.T) {
	env := SSEEnvelope{
		ID:    "42",
		Event: SSEEventToolStart,
		RunID: "run-1",
		Data: SSEToolStartPayload{
			CallID:   "call-1",
			ToolName: "memory_upsert",
		},
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal sse envelope: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal sse envelope: %v", err)
	}
	if decoded["event"] != string(SSEEventToolStart) {
		t.Fatalf("unexpected event: %v", decoded["event"])
	}

	userEvt := UserEventEnvelope{
		Event:  UserEventAccountRevoked,
		UserID: "u-1",
		Data: AccountRevokedEventData{
			Reason:       "disabled",
			Status:       UserStatusDisabled,
			TokenVersion: 2,
		},
	}
	if _, err := json.Marshal(userEvt); err != nil {
		t.Fatalf("marshal user event: %v", err)
	}
}

func TestNormalizeBotAvatarIconAndColor(t *testing.T) {
	if DefaultBotAvatarIcon != "clover" {
		t.Fatalf("DefaultBotAvatarIcon = %q, want %q", DefaultBotAvatarIcon, "clover")
	}
	if DefaultSceneIcon != "spark" {
		t.Fatalf("DefaultSceneIcon = %q, want %q", DefaultSceneIcon, "spark")
	}
	if len(ValidBotAvatarIcons) != 14 {
		t.Fatalf("expected 14 valid 3D bot avatar shapes, got %d", len(ValidBotAvatarIcons))
	}
	if len(ValidSceneIcons) != 16 {
		t.Fatalf("expected 16 valid non-bot scene icons, got %d", len(ValidSceneIcons))
	}
	if len(ValidBotAvatarColors) != 11 {
		t.Fatalf("expected 11 valid bot avatar colors, got %d", len(ValidBotAvatarColors))
	}

	for _, icon := range ValidBotAvatarIcons {
		if !IsValidBotAvatarIcon(icon) {
			t.Fatalf("IsValidBotAvatarIcon(%q) = false, want true", icon)
		}
		if got := NormalizeBotAvatarIcon(icon); got != icon {
			t.Fatalf("NormalizeBotAvatarIcon(%q) = %q, want %q", icon, got, icon)
		}
		if got := NormalizeBotAvatarIcon("  " + icon + "  "); got != icon {
			t.Fatalf("NormalizeBotAvatarIcon trimmed(%q) = %q, want %q", icon, got, icon)
		}
	}

	// Deterministic, surjective 16-legacy -> 14-new mapping (PRD §3.3)
	legacyCases := []struct {
		in   string
		want string
	}{
		{"", DefaultBotAvatarIcon},
		{"spark", "clover"},
		{"sparkles", "clover"},
		{"SPARKLES", "clover"},
		{"terminal", "square"},
		{"TERMINAL", "square"},
		{"feather", "flower"},
		{"book", "teardrop"},
		{"compass", "sparkle"},
		{"bolt", "star"},
		{"coffee", "blob"},
		{"bulb", "cloud"},
		{"globe", "tablet"},
		{"calendar", "house"},
		{"chart", "hex"},
		{"wallet", "wedge"},
		{"plane", "cloud"},
		{"heart", "heart"},
		{"music", "star"},
		{"briefcase", "gem"},
		{"🤖", DefaultBotAvatarIcon},
		{"F", DefaultBotAvatarIcon},
		{"unknown-icon", DefaultBotAvatarIcon},
	}
	covered := make(map[string]bool, len(ValidBotAvatarIcons))
	for _, tc := range legacyCases {
		got := NormalizeBotAvatarIcon(tc.in)
		if got != tc.want {
			t.Fatalf("NormalizeBotAvatarIcon(%q) = %q, want %q", tc.in, got, tc.want)
		}
		// Idempotency: normalizing again must keep the exact same 3D shape.
		if again := NormalizeBotAvatarIcon(got); again != got {
			t.Fatalf("NormalizeBotAvatarIcon idempotency(%q) = %q, want %q", got, again, got)
		}
		covered[got] = true
	}
	for _, shape := range ValidBotAvatarIcons {
		if !covered[shape] {
			t.Fatalf("legacy mapping is not surjective: 3D shape %q not covered", shape)
		}
	}

	// Non-Bot 16 flat scene icons stay strictly decoupled.
	for _, icon := range ValidSceneIcons {
		if !IsValidSceneIcon(icon) {
			t.Fatalf("IsValidSceneIcon(%q) = false, want true", icon)
		}
		if got := NormalizeSceneIcon(icon); got != icon {
			t.Fatalf("NormalizeSceneIcon(%q) = %q, want %q", icon, got, icon)
		}
	}
	if IsValidSceneIcon("clover") || IsValidSceneIcon("teardrop") || IsValidSceneIcon("gem") {
		t.Fatalf("Bot-only 3D shape IDs must not pass IsValidSceneIcon")
	}
	if IsValidBotAvatarIcon("spark") || IsValidBotAvatarIcon("terminal") || IsValidBotAvatarIcon("briefcase") {
		t.Fatalf("Non-Bot scene icon IDs (except shared heart) must not pass IsValidBotAvatarIcon")
	}
	if got := NormalizeSceneIcon("sparkles"); got != DefaultSceneIcon {
		t.Fatalf("NormalizeSceneIcon(sparkles) = %q, want %q", got, DefaultSceneIcon)
	}
	if got := NormalizeSceneIcon("clover"); got != DefaultSceneIcon {
		t.Fatalf("NormalizeSceneIcon(clover) = %q, want %q", got, DefaultSceneIcon)
	}

	for _, color := range ValidBotAvatarColors {
		if got := NormalizeBotAvatarColor(color); got != color {
			t.Fatalf("NormalizeBotAvatarColor(%q) = %q, want %q", color, got, color)
		}
	}

	colorCases := []struct {
		in   string
		want string
	}{
		{"", DefaultBotAvatarColor},
		{"EMERALD", "emerald"},
		{"  Sky  ", "sky"},
		// Legacy V4.1/V4.2 hex mappings
		{"#169A56", "emerald"},
		{"#966748", "caramel"},
		{"#DF7216", "orange"},
		{"#7356E8", "violet"},
		{"#12A164", "teal"},
		{"#DC3B4B", "coral"},
		// V5.5 pure neutral & legacy V4.4 hex aliases
		{"#171717", "graphite"},
		{"#E5E5E5", "graphite"},
		{"#1C1C1E", "graphite"},
		{"#737373", "slate"},
		{"#6B7280", "slate"},
		// Case-insensitive and nearest hex fallback
		{"#1d84ff", "sky"},
		{"#1E80FA", "sky"},
		{"#FF0022", "coral"},
		{"#111111", "graphite"},
		// Unknown strings fall back to DefaultBotAvatarColor (graphite)
		{"not-a-color", DefaultBotAvatarColor},
		{"#ZZZZZZ", DefaultBotAvatarColor},
	}
	for _, tc := range colorCases {
		if got := NormalizeBotAvatarColor(tc.in); got != tc.want {
			t.Fatalf("NormalizeBotAvatarColor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBotDTOSerialization_MinimalV15Contract(t *testing.T) {
	dto := BotDTO{
		ID:          "bot-1",
		UserID:      "user-1",
		Name:        "Fairy",
		AvatarIcon:  DefaultBotAvatarIcon,
		AvatarColor: DefaultBotAvatarColor,
		IsDefault:   true,
		IsPinned:    true,
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal BotDTO: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal BotDTO: %v", err)
	}
	if m["avatar_icon"] != DefaultBotAvatarIcon || m["avatar_color"] != DefaultBotAvatarColor {
		t.Fatalf("unexpected avatar fields: %+v", m)
	}
	for _, removed := range []string{"avatar", "bio", "system_prompt", "model_id", "auto_memory_enabled"} {
		if _, exists := m[removed]; exists {
			t.Fatalf("deprecated field %q must not appear in BotDTO JSON: %s", removed, string(raw))
		}
	}
}

func TestV16BotSectionsAndOrganizeProtocolSerialization(t *testing.T) {
	secID := "sec-1"
	dto := BotDTO{
		ID:          "bot-1",
		UserID:      "user-1",
		Name:        "Work Helper",
		AvatarIcon:  "briefcase",
		AvatarColor: "sky",
		SectionID:   &secID,
		SortOrder:   3,
		PinnedOrder: 1,
		IsPinned:    true,
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal BotDTO with section: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal BotDTO: %v", err)
	}
	if m["section_id"] != "sec-1" || m["sort_order"] != float64(3) || m["pinned_order"] != float64(1) {
		t.Fatalf("unexpected v1.6 BotDTO fields: %+v", m)
	}

	// Ungrouped bot omits section_id
	ungrouped := BotDTO{ID: "bot-2", Name: "Ungrouped"}
	rawUngrouped, err := json.Marshal(ungrouped)
	if err != nil {
		t.Fatalf("marshal ungrouped BotDTO: %v", err)
	}
	var mu map[string]any
	if err := json.Unmarshal(rawUngrouped, &mu); err != nil {
		t.Fatalf("unmarshal ungrouped BotDTO: %v", err)
	}
	if _, exists := mu["section_id"]; exists {
		t.Fatalf("expected section_id omitted when nil, got %s", string(rawUngrouped))
	}

	// BotSectionDTO + SyncBootstrapResponse + UserEventBotSectionUpdated
	sec := BotSectionDTO{
		ID:        "sec-1",
		UserID:    "user-1",
		Name:      "工作",
		SortOrder: 0,
	}
	boot := SyncBootstrapResponse{
		Bots:        []BotDTO{dto},
		BotSections: []BotSectionDTO{sec},
	}
	rawBoot, err := json.Marshal(boot)
	if err != nil {
		t.Fatalf("marshal SyncBootstrapResponse: %v", err)
	}
	var decodedBoot SyncBootstrapResponse
	if err := json.Unmarshal(rawBoot, &decodedBoot); err != nil {
		t.Fatalf("unmarshal SyncBootstrapResponse: %v", err)
	}
	if len(decodedBoot.BotSections) != 1 || decodedBoot.BotSections[0].Name != "工作" {
		t.Fatalf("unexpected decoded bot_sections: %+v", decodedBoot.BotSections)
	}

	pinned := true
	idx := 0
	orgReq := OrganizeBotRequest{
		IsPinned:    &pinned,
		SectionID:   &secID,
		TargetIndex: &idx,
	}
	rawOrg, err := json.Marshal(orgReq)
	if err != nil {
		t.Fatalf("marshal OrganizeBotRequest: %v", err)
	}
	var decodedOrg OrganizeBotRequest
	if err := json.Unmarshal(rawOrg, &decodedOrg); err != nil {
		t.Fatalf("unmarshal OrganizeBotRequest: %v", err)
	}
	if decodedOrg.IsPinned == nil || !*decodedOrg.IsPinned || decodedOrg.SectionID == nil || *decodedOrg.SectionID != secID || decodedOrg.TargetIndex == nil || *decodedOrg.TargetIndex != 0 {
		t.Fatalf("unexpected decoded OrganizeBotRequest: %+v", decodedOrg)
	}

	evt := UserEventEnvelope{
		Event:  UserEventBotSectionUpdated,
		UserID: "user-1",
		Data: BotSectionUpdatedEventData{
			SectionID: sec.ID,
			Section:   &sec,
		},
	}
	if _, err := json.Marshal(evt); err != nil {
		t.Fatalf("marshal UserEventBotSectionUpdated: %v", err)
	}
}

func TestV17PureUSDAndModelDiscoveryProtocolSerialization(t *testing.T) {
	settings := SystemSettingsDTO{
		MemoryBudget: MemoryBudgetConfig{
			HotMaxTokens:    2500,
			HotMaxCount:     100,
			SoftBufferRatio: 0.2,
		},
	}
	rawSettings, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal SystemSettingsDTO: %v", err)
	}
	var settingsMap map[string]any
	if err := json.Unmarshal(rawSettings, &settingsMap); err != nil {
		t.Fatalf("unmarshal SystemSettingsDTO: %v", err)
	}
	if _, exists := settingsMap["usd_to_cny_rate"]; exists {
		t.Fatalf("usd_to_cny_rate must not exist in SystemSettingsDTO: %s", string(rawSettings))
	}

	usageResp := UserUsageResponse{
		AllTime: UsagePeriodSummary{
			Total: TokenUsageSummary{
				RequestCount:  2,
				InputTokens:   1000,
				OutputTokens:  500,
				CostUSDMicros: 21000,
			},
		},
	}
	rawUsage, err := json.Marshal(usageResp)
	if err != nil {
		t.Fatalf("marshal UserUsageResponse: %v", err)
	}
	var usageMap map[string]any
	if err := json.Unmarshal(rawUsage, &usageMap); err != nil {
		t.Fatalf("unmarshal UserUsageResponse: %v", err)
	}
	if _, exists := usageMap["usd_to_cny_rate"]; exists {
		t.Fatalf("usd_to_cny_rate must not exist in UserUsageResponse: %s", string(rawUsage))
	}
	allTime := usageMap["all_time"].(map[string]any)["total"].(map[string]any)
	if _, exists := allTime["cost_cny_micros"]; exists {
		t.Fatalf("cost_cny_micros must not exist in TokenUsageSummary: %s", string(rawUsage))
	}

	lookupResp := LookupModelMetadataResponse{
		Found:  true,
		Source: "models.dev",
		Match: &ModelCatalogLookupMatch{
			CatalogProvider:       "anthropic",
			CatalogModelID:        "claude-sonnet-4-20250514",
			DisplayName:           "Claude Sonnet 4",
			ContextWindow:         200000,
			MaxOutputTokens:       64000,
			PriceInputMicros:      3_000_000,
			PriceCacheWriteMicros: 3_750_000,
			PriceCacheReadMicros:  300_000,
			PriceOutputMicros:     15_000_000,
			SupportsTools:         true,
			SupportsCaching:       true,
		},
	}
	rawLookup, err := json.Marshal(lookupResp)
	if err != nil {
		t.Fatalf("marshal LookupModelMetadataResponse: %v", err)
	}
	var decodedLookup LookupModelMetadataResponse
	if err := json.Unmarshal(rawLookup, &decodedLookup); err != nil {
		t.Fatalf("unmarshal LookupModelMetadataResponse: %v", err)
	}
	if !decodedLookup.Found || decodedLookup.Match == nil || decodedLookup.Match.PriceInputMicros != 3_000_000 {
		t.Fatalf("unexpected decoded lookup response: %+v", decodedLookup)
	}
}

func TestV18UserAvatarChangePasswordAndUserUpdatedSerialization(t *testing.T) {
	uNoAvatar := UserDTO{
		ID:       "u-1",
		Email:    "a@example.com",
		Nickname: "Alice",
		Role:     RoleUser,
		Status:   UserStatusActive,
	}
	rawNo, err := json.Marshal(uNoAvatar)
	if err != nil {
		t.Fatalf("marshal UserDTO without avatar: %v", err)
	}
	var mNo map[string]any
	if err := json.Unmarshal(rawNo, &mNo); err != nil {
		t.Fatalf("unmarshal UserDTO without avatar: %v", err)
	}
	if _, exists := mNo["avatar_url"]; exists {
		t.Fatalf("expected avatar_url omitted when empty: %s", string(rawNo))
	}

	uWithAvatar := uNoAvatar
	uWithAvatar.AvatarURL = "/v1/users/u-1/avatar?v=12345"
	rawWith, err := json.Marshal(uWithAvatar)
	if err != nil {
		t.Fatalf("marshal UserDTO with avatar: %v", err)
	}
	var decodedUser UserDTO
	if err := json.Unmarshal(rawWith, &decodedUser); err != nil {
		t.Fatalf("unmarshal UserDTO with avatar: %v", err)
	}
	if decodedUser.AvatarURL != "/v1/users/u-1/avatar?v=12345" {
		t.Fatalf("unexpected avatar_url: %q", decodedUser.AvatarURL)
	}

	cpReq := ChangePasswordRequest{
		CurrentPassword: "OldPassword123!",
		NewPassword:     "NewPassword456!",
	}
	rawCP, err := json.Marshal(cpReq)
	if err != nil {
		t.Fatalf("marshal ChangePasswordRequest: %v", err)
	}
	var decodedCP ChangePasswordRequest
	if err := json.Unmarshal(rawCP, &decodedCP); err != nil {
		t.Fatalf("unmarshal ChangePasswordRequest: %v", err)
	}
	if decodedCP.CurrentPassword != cpReq.CurrentPassword || decodedCP.NewPassword != cpReq.NewPassword {
		t.Fatalf("unexpected ChangePasswordRequest: %+v", decodedCP)
	}

	evt := UserEventEnvelope{
		Event:  UserEventUserUpdated,
		UserID: "u-1",
		Data:   UserUpdatedEventData{User: uWithAvatar},
	}
	rawEvt, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal UserEventUserUpdated: %v", err)
	}
	var mEvt map[string]any
	if err := json.Unmarshal(rawEvt, &mEvt); err != nil {
		t.Fatalf("unmarshal UserEventUserUpdated: %v", err)
	}
	if mEvt["event"] != string(UserEventUserUpdated) {
		t.Fatalf("unexpected event type: %v", mEvt["event"])
	}
	if MaxUserAvatarBytes != 2*1024*1024 {
		t.Fatalf("unexpected MaxUserAvatarBytes: %d", MaxUserAvatarBytes)
	}
}

func TestV22ConnectorsMCPAndApprovalsSerialization(t *testing.T) {
	if !MCPTransportStreamableHTTP.IsValid() || MCPTransport("sse").IsValid() {
		t.Fatal("unexpected MCPTransport validation: only streamable_http must be valid")
	}
	if OAuthConfigModeAuto != "auto" || OAuthConfigModeManual != "manual" {
		t.Fatal("unexpected OAuthConfigMode constants")
	}
	appID := "app-uuid-1"
	if OAuthAppSourceKey(appID) != "oauth:app-uuid-1" {
		t.Fatalf("unexpected OAuthAppSourceKey: %s", OAuthAppSourceKey(appID))
	}
	if MCPSourceKey("srv-1") != "mcp:srv-1" {
		t.Fatal("unexpected MCP source key")
	}
	if ErrOAuthConfigRequired != "ERR_OAUTH_CONFIG_REQUIRED" {
		t.Fatalf("unexpected ErrOAuthConfigRequired: %s", ErrOAuthConfigRequired)
	}

	adminApp := AdminOAuthConnectorAppDTO{
		ID:             appID,
		Name:           "团队文档",
		Description:    "访问团队知识库",
		Icon:           "book",
		Color:          "sky",
		MCPEndpointURL: "https://mcp.example.com/mcp",
		AllowPrivateIP: true,
		ConfigMode:     OAuthConfigModeAuto,
		CallbackURL:    "https://fairy.example.com/v1/oauth/callback",
		AuthMode:       "auto_dcr",
		IsEnabled:      true,
	}
	rawApp, err := json.Marshal(adminApp)
	if err != nil {
		t.Fatalf("marshal AdminOAuthConnectorAppDTO: %v", err)
	}
	var decodedApp AdminOAuthConnectorAppDTO
	if err := json.Unmarshal(rawApp, &decodedApp); err != nil {
		t.Fatalf("unmarshal AdminOAuthConnectorAppDTO: %v", err)
	}
	if decodedApp.Icon != "book" || decodedApp.Color != "sky" || !decodedApp.AllowPrivateIP || decodedApp.ConfigMode != OAuthConfigModeAuto {
		t.Fatalf("unexpected decoded AdminOAuthConnectorAppDTO: %+v", decodedApp)
	}

	botConn := BotConnectorItemDTO{
		SourceKey:      OAuthAppSourceKey(appID),
		Kind:           BotConnectorKindOAuth,
		DisplayName:    "团队文档",
		Icon:           "book",
		Color:          "sky",
		IsEnabled:      true,
		AllowPrivateIP: true,
	}
	rawBotConn, err := json.Marshal(botConn)
	if err != nil {
		t.Fatalf("marshal BotConnectorItemDTO: %v", err)
	}
	var decodedBotConn BotConnectorItemDTO
	if err := json.Unmarshal(rawBotConn, &decodedBotConn); err != nil {
		t.Fatalf("unmarshal BotConnectorItemDTO: %v", err)
	}
	if decodedBotConn.Icon != "book" || decodedBotConn.Color != "sky" || !decodedBotConn.AllowPrivateIP {
		t.Fatalf("unexpected decoded BotConnectorItemDTO: %+v", decodedBotConn)
	}

	approval := ToolApprovalDTO{
		ID:           "apr-1",
		OperationID:  "op-1",
		BotID:        "bot-1",
		MessageID:    "msg-1",
		Source:       ToolApprovalSourceChat,
		SourceKey:    OAuthAppSourceKey(appID),
		ServiceLabel: "团队文档",
		Icon:         "book",
		Color:        "sky",
		ToolCallID:   "call-1",
		ToolName:     "oauth_appuuid1_create_page",
		HumanTitle:   "在团队文档中创建页面",
		HumanFields: []ToolApprovalFieldDTO{
			{Label: "标题", Value: "产品评审"},
		},
		RiskLevel: ToolApprovalRiskWrite,
		Status:    ToolApprovalPending,
	}
	msg := MessageDTO{
		ID:        "msg-1",
		Status:    MessageStatusAwaitingApproval,
		Approvals: []ToolApprovalDTO{approval},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal MessageDTO with approvals: %v", err)
	}
	var decoded MessageDTO
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal MessageDTO with approvals: %v", err)
	}
	if decoded.Status != MessageStatusAwaitingApproval || len(decoded.Approvals) != 1 || decoded.Approvals[0].Icon != "book" || decoded.Approvals[0].Color != "sky" {
		t.Fatalf("unexpected decoded message: %+v", decoded)
	}

	connEvt := UserEventEnvelope{
		Event:  UserEventConnectionUpdated,
		UserID: "u-1",
		Data: ConnectionUpdatedEventData{
			Kind:      "oauth",
			AppID:     appID,
			SourceKey: OAuthAppSourceKey(appID),
			Status:    string(OAuthStatusConnected),
		},
	}
	rawConnEvt, err := json.Marshal(connEvt)
	if err != nil {
		t.Fatalf("marshal connection_updated event: %v", err)
	}
	var connEvtMap map[string]any
	if err := json.Unmarshal(rawConnEvt, &connEvtMap); err != nil {
		t.Fatalf("unmarshal connection_updated event: %v", err)
	}
	dataMap := connEvtMap["data"].(map[string]any)
	if dataMap["app_id"] != appID {
		t.Fatalf("expected app_id %q in connection_updated event, got %+v", appID, dataMap)
	}

	evt := UserEventEnvelope{
		Event:  UserEventApprovalUpdated,
		UserID: "u-1",
		Data: ApprovalUpdatedEventData{
			BotID:     "bot-1",
			MessageID: "msg-1",
			Approval:  approval,
		},
	}
	if _, err := json.Marshal(evt); err != nil {
		t.Fatalf("marshal approval_updated event: %v", err)
	}
}

func TestV23SchedulesAndScheduledRunUsageSerialization(t *testing.T) {
	if !CallTypeScheduledRun.IsValid() {
		t.Fatal("expected CallTypeScheduledRun to be valid")
	}
	if CallTypeToGroup(CallTypeScheduledRun) != CallGroupScheduled {
		t.Fatalf("CallTypeToGroup(scheduled_run) = %s, want %s", CallTypeToGroup(CallTypeScheduledRun), CallGroupScheduled)
	}
	for _, k := range []ScheduleKind{ScheduleKindOnce, ScheduleKindDaily, ScheduleKindWeekdays, ScheduleKindWeekly, ScheduleKindMonthly} {
		if !k.IsValid() {
			t.Fatalf("expected ScheduleKind %q to be valid", k)
		}
	}
	if ScheduleKind("cron").IsValid() {
		t.Fatal("cron must not be a valid ScheduleKind")
	}

	dom := 15
	dto := ScheduleDTO{
		ID:             "sch-1",
		UserID:         "u-1",
		BotID:          "bot-1",
		BotName:        "Fairy",
		Title:          "每日早报",
		Instruction:    "总结今天日程",
		Kind:           ScheduleKindMonthly,
		TimeOfDay:      "08:30",
		DayOfMonth:     &dom,
		Timezone:       "Asia/Shanghai",
		Status:         ScheduleStatusActive,
		CreatedBy:      "chat",
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal ScheduleDTO: %v", err)
	}
	var decoded ScheduleDTO
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal ScheduleDTO: %v", err)
	}
	if decoded.Kind != ScheduleKindMonthly || decoded.DayOfMonth == nil || *decoded.DayOfMonth != 15 || decoded.Timezone != "Asia/Shanghai" {
		t.Fatalf("unexpected decoded ScheduleDTO: %+v", decoded)
	}

	updEvt := UserEventEnvelope{
		Event:  UserEventScheduleUpdated,
		UserID: "u-1",
		Data: ScheduleUpdatedEventData{
			ScheduleID: dto.ID,
			BotID:      dto.BotID,
			Schedule:   &dto,
		},
	}
	if _, err := json.Marshal(updEvt); err != nil {
		t.Fatalf("marshal schedule_updated event: %v", err)
	}

	trigEvt := UserEventEnvelope{
		Event:  UserEventScheduleTriggered,
		UserID: "u-1",
		Data: ScheduleTriggeredEventData{
			BotID:         "bot-1",
			BotName:       "Fairy",
			ScheduleID:    "sch-1",
			ScheduleRunID: "run-1",
			MessageID:     "msg-1",
			Preview:       "今日日程摘要",
		},
	}
	if _, err := json.Marshal(trigEvt); err != nil {
		t.Fatalf("marshal schedule_triggered event: %v", err)
	}

	pol := DefaultSchedulePolicy()
	if pol.MaxActivePerUser != 20 || pol.CatchupWindowMinutes != 15 || pol.OnceLateNoticeMaxHours != 24 || pol.MaxConsecutiveFailures != 3 {
		t.Fatalf("unexpected default schedule policy: %+v", pol)
	}
}

func TestV27ModelAPIFormatAndSupportsCachingDefaults(t *testing.T) {
	if NormalizeModelAPIFormat("") != ModelAPIFormatAuto {
		t.Fatalf("empty api_format should normalize to auto")
	}
	if NormalizeModelAPIFormat(" OpenAI_Responses ") != ModelAPIFormatOpenAIResponses {
		t.Fatalf("expected openai_responses normalization")
	}
	if !ModelAPIFormatAuto.IsValid() || !ModelAPIFormatOpenAIChat.IsValid() || !ModelAPIFormatOpenAIResponses.IsValid() {
		t.Fatalf("expected built-in ModelAPIFormat values to be valid")
	}
	if ModelAPIFormat("legacy_v1").IsValid() {
		t.Fatalf("unexpected valid api_format")
	}

	// InferDefaultSupportsCaching matrix
	cases := []struct {
		provider ModelProvider
		modelID  string
		want     bool
	}{
		{ProviderAnthropic, "claude-sonnet-4-20250514", true},
		{ProviderAnthropic, "claude-3-5-sonnet-20241022", true},
		{ProviderAnthropic, "claude-3-7-sonnet", true},
		{ProviderOpenAICompat, "anthropic/claude-sonnet-4", true},
		{ProviderOpenAICompat, "openai/gpt-4o-mini", true},
		{ProviderOpenAICompat, "gpt-4.1", true},
		{ProviderOpenAICompat, "gpt-5", true},
		{ProviderOpenAICompat, "o3-mini", true},
		{ProviderOpenAICompat, "o4-mini", true},
		{ProviderOpenAICompat, "deepseek/deepseek-chat", true},
		{ProviderGemini, "gemini-2.5-pro", true},
		{ProviderGemini, "gemini-3-flash-preview", true},
		{ProviderOpenAICompat, "google/gemini-2.5-flash", true},
		{ProviderOpenAICompat, "gpt-3.5-turbo", false},
		{ProviderOpenAICompat, "meta-llama/llama-3.3-70b", false},
		{ProviderEmbedding, "text-embedding-3-small", false},
	}
	for _, tc := range cases {
		if got := InferDefaultSupportsCaching(tc.provider, tc.modelID); got != tc.want {
			t.Errorf("InferDefaultSupportsCaching(%q, %q) = %v, want %v", tc.provider, tc.modelID, got, tc.want)
		}
	}

	// CreateModelRequest JSON unmarshaling distinguishes omitted SupportsCaching (nil) vs explicit false/true.
	var omitted CreateModelRequest
	if err := json.Unmarshal([]byte(`{"provider":"openai_compat","provider_model_id":"gpt-5","display_name":"GPT-5","api_format":"openai_responses"}`), &omitted); err != nil {
		t.Fatalf("unmarshal omitted CreateModelRequest: %v", err)
	}
	if omitted.SupportsCaching != nil {
		t.Fatalf("expected nil SupportsCaching when omitted, got %v", *omitted.SupportsCaching)
	}
	if omitted.APIFormat != string(ModelAPIFormatOpenAIResponses) {
		t.Fatalf("expected api_format=openai_responses, got %q", omitted.APIFormat)
	}

	var explicitFalse CreateModelRequest
	if err := json.Unmarshal([]byte(`{"provider":"openai_compat","provider_model_id":"gpt-5","display_name":"GPT-5","supports_caching":false}`), &explicitFalse); err != nil {
		t.Fatalf("unmarshal explicit false CreateModelRequest: %v", err)
	}
	if explicitFalse.SupportsCaching == nil || *explicitFalse.SupportsCaching {
		t.Fatalf("expected explicit false SupportsCaching pointer")
	}
}

func TestV28MemoryExtractHealthAndMemoryDTOIsolation(t *testing.T) {
	for _, st := range []MemoryExtractHealthStatus{
		MemoryExtractHealthOK,
		MemoryExtractHealthEmpty,
		MemoryExtractHealthDegraded,
	} {
		if !st.IsValid() {
			t.Fatalf("expected %q to be valid MemoryExtractHealthStatus", st)
		}
	}
	if MemoryExtractHealthStatus("error").IsValid() {
		t.Fatal("unexpected valid status for 'error'")
	}

	now := time.Now().UTC().Truncate(time.Second)
	settings := SystemSettingsDTO{
		MemoryExtractHealth: &MemoryExtractHealthDTO{
			Status:              MemoryExtractHealthDegraded,
			ConsecutiveFailures: 3,
			LastFailureAt:       &now,
			LastErrorSummary:    "记忆模型鉴权失败（403），请检查模型配置或 API Key",
		},
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal SystemSettingsDTO: %v", err)
	}
	var decoded SystemSettingsDTO
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal SystemSettingsDTO: %v", err)
	}
	if decoded.MemoryExtractHealth == nil ||
		decoded.MemoryExtractHealth.Status != MemoryExtractHealthDegraded ||
		decoded.MemoryExtractHealth.ConsecutiveFailures != 3 ||
		decoded.MemoryExtractHealth.LastErrorSummary != "记忆模型鉴权失败（403），请检查模型配置或 API Key" {
		t.Fatalf("unexpected decoded MemoryExtractHealth: %+v", decoded.MemoryExtractHealth)
	}

	// Verify omitempty when nil.
	emptyRaw, err := json.Marshal(SystemSettingsDTO{})
	if err != nil {
		t.Fatalf("marshal empty SystemSettingsDTO: %v", err)
	}
	if strings.Contains(string(emptyRaw), "memory_extract_health") {
		t.Fatalf("expected memory_extract_health to be omitted when nil, got %s", string(emptyRaw))
	}

	// Redline: ordinary user MemoryDTO must NOT expose any V2.8 internal technical fields.
	memRaw, err := json.Marshal(MemoryDTO{
		ID:      "m-1",
		UserID:  "u-1",
		Scope:   MemoryScopeGlobal,
		Tier:    MemoryTierHot,
		Status:  MemoryStatusActive,
		Content: "喜欢喝拿铁",
		Source:  MemorySourceAuto,
		Version: 1,
	})
	if err != nil {
		t.Fatalf("marshal MemoryDTO: %v", err)
	}
	memStr := string(memRaw)
	for _, forbidden := range []string{"memory_kind", "access_count", "last_accessed_at", "valid_from", "valid_until", "superseded_by", "fact_group_id", "search_tokens"} {
		if strings.Contains(memStr, forbidden) {
			t.Fatalf("MemoryDTO must not expose internal field %q: %s", forbidden, memStr)
		}
	}
}

func TestV210AttachmentConstantsAndStorageAdminDTOs(t *testing.T) {
	if MaxAttachmentLLMImageBytes != 3_700_000 {
		t.Fatalf("MaxAttachmentLLMImageBytes = %d, want 3700000", MaxAttachmentLLMImageBytes)
	}
	base64Len := ((MaxAttachmentLLMImageBytes + 2) / 3) * 4
	if base64Len >= 5_000_000 {
		t.Fatalf("base64 length %d must stay strictly < 5000000 bytes", base64Len)
	}

	extSet := make(map[string]struct{})
	for _, ext := range AllowedAttachmentPickerExtensions() {
		extSet[ext] = struct{}{}
	}
	for _, want := range []string{"xlsx", "pptx", "docx", "pdf", "png", "jpg", "csv"} {
		if _, ok := extSet[want]; !ok {
			t.Fatalf("AllowedAttachmentPickerExtensions missing %q", want)
		}
	}

	// Ordinary-user redline: AttachmentDTO must never expose internal storage driver or bucket.
	attRaw, err := json.Marshal(AttachmentDTO{
		ID:         "att-1",
		BotID:      "bot-1",
		Kind:       AttachmentKindDocument,
		Filename:   "budget.xlsx",
		MIMEType:   AttachmentMIMEXLSX,
		SizeBytes:  1024,
		ContentURL: "/v1/attachments/att-1/content",
		Status:     AttachmentStatusAttached,
	})
	if err != nil {
		t.Fatalf("marshal AttachmentDTO: %v", err)
	}
	attStr := string(attRaw)
	for _, forbidden := range []string{"storage_driver", "storage_bucket", "storage_key", "secret_access_key"} {
		if strings.Contains(attStr, forbidden) {
			t.Fatalf("AttachmentDTO must not expose %q: %s", forbidden, attStr)
		}
	}

	// Admin AttachmentStorageConfigDTO must never include plaintext or ciphertext secret keys.
	now := time.Now().UTC().Truncate(time.Second)
	cfgDTO := AttachmentStorageConfigDTO{
		Driver: AttachmentStorageDriverS3,
		Source: AttachmentStorageSourceAdmin,
		S3: &AttachmentStorageS3ConfigDTO{
			Endpoint:             "https://s3.cn-east-1.qiniucs.com",
			Region:               "cn-east-1",
			Bucket:               "fairy-prod",
			AccessKeyID:          "AKIA123456",
			HasSecretKey:         true,
			SecretKeyMasked:      "****9x2f",
			KeyPrefix:            "fairy/attachments",
			PathStyle:            false,
			AllowPrivateEndpoint: false,
		},
		UpdatedAt: &now,
	}
	rawCfg, err := json.Marshal(cfgDTO)
	if err != nil {
		t.Fatalf("marshal AttachmentStorageConfigDTO: %v", err)
	}
	cfgStr := string(rawCfg)
	for _, forbidden := range []string{"secret_access_key", "secret_access_key_ciphertext"} {
		if strings.Contains(cfgStr, forbidden) {
			t.Fatalf("AttachmentStorageConfigDTO must never expose %q: %s", forbidden, cfgStr)
		}
	}

	settings := SystemSettingsDTO{AttachmentStorage: &cfgDTO}
	rawSettings, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal SystemSettingsDTO: %v", err)
	}
	var decodedSettings SystemSettingsDTO
	if err := json.Unmarshal(rawSettings, &decodedSettings); err != nil {
		t.Fatalf("unmarshal SystemSettingsDTO: %v", err)
	}
	if decodedSettings.AttachmentStorage == nil ||
		decodedSettings.AttachmentStorage.Driver != AttachmentStorageDriverS3 ||
		decodedSettings.AttachmentStorage.Source != AttachmentStorageSourceAdmin ||
		decodedSettings.AttachmentStorage.S3 == nil ||
		!decodedSettings.AttachmentStorage.S3.HasSecretKey ||
		decodedSettings.AttachmentStorage.S3.SecretKeyMasked != "****9x2f" {
		t.Fatalf("unexpected decoded AttachmentStorage: %+v", decodedSettings.AttachmentStorage)
	}

	emptySettingsRaw, err := json.Marshal(SystemSettingsDTO{})
	if err != nil {
		t.Fatalf("marshal empty SystemSettingsDTO: %v", err)
	}
	if strings.Contains(string(emptySettingsRaw), "attachment_storage") {
		t.Fatalf("expected attachment_storage omitted when nil, got %s", string(emptySettingsRaw))
	}

	if !AttachmentStorageDriverLocal.IsValid() || !AttachmentStorageDriverS3.IsValid() || AttachmentStorageDriver("gcs").IsValid() {
		t.Fatal("unexpected AttachmentStorageDriver.IsValid() result")
	}

	testReq := TestAttachmentStorageRequest{
		S3: &UpdateAttachmentStorageS3Request{
			Endpoint:        "https://s3.cn-east-1.qiniucs.com",
			Region:          "cn-east-1",
			Bucket:          "fairy-prod",
			AccessKeyID:     "AKIA123456",
			SecretAccessKey: "super-secret",
		},
	}
	if _, err := json.Marshal(testReq); err != nil {
		t.Fatalf("marshal TestAttachmentStorageRequest: %v", err)
	}
	testResp := TestAttachmentStorageResponse{
		OK:        true,
		Stage:     "complete",
		LatencyMs: 184,
		Message:   "连接正常（184 ms）：读写删探针已通过",
	}
	respRaw, err := json.Marshal(testResp)
	if err != nil {
		t.Fatalf("marshal TestAttachmentStorageResponse: %v", err)
	}
	var decodedResp TestAttachmentStorageResponse
	if err := json.Unmarshal(respRaw, &decodedResp); err != nil {
		t.Fatalf("unmarshal TestAttachmentStorageResponse: %v", err)
	}
	if !decodedResp.OK || decodedResp.Stage != "complete" || decodedResp.LatencyMs != 184 {
		t.Fatalf("unexpected decoded TestAttachmentStorageResponse: %+v", decodedResp)
	}
}

func TestV220OAuthConnectorIconDTOsAndBackwardCompat(t *testing.T) {
	ts := time.Date(2026, 12, 30, 5, 30, 0, 123_000_000, time.UTC)
	wantURL := "/v1/connectors/oauth-apps/app-123/icon?v=1798608600123"
	if got := OAuthAppIconURL("app-123", &ts); got != wantURL {
		t.Fatalf("OAuthAppIconURL = %q, want %q", got, wantURL)
	}
	wantEscapedURL := "/v1/connectors/oauth-apps/app%2F1%3Fx=2%23frag/icon?v=1798608600123"
	if got := OAuthAppIconURL("app/1?x=2#frag", &ts); got != wantEscapedURL {
		t.Fatalf("OAuthAppIconURL escaped = %q, want %q", got, wantEscapedURL)
	}
	if got := OAuthAppIconURL("app-123", nil); got != "" {
		t.Fatalf("expected empty URL for nil timestamp, got %q", got)
	}
	if got := OAuthAppIconURL("", &ts); got != "" {
		t.Fatalf("expected empty URL for empty appID, got %q", got)
	}

	adminDTO := AdminOAuthConnectorAppDTO{
		ID:            "app-123",
		Name:          "Linear",
		Icon:          DefaultSceneIcon,
		Color:         DefaultBotAvatarColor,
		IconURL:       wantURL,
		IconUpdatedAt: &ts,
	}
	rawAdmin, err := json.Marshal(adminDTO)
	if err != nil {
		t.Fatalf("marshal AdminOAuthConnectorAppDTO: %v", err)
	}
	var adminMap map[string]any
	if err := json.Unmarshal(rawAdmin, &adminMap); err != nil {
		t.Fatalf("unmarshal AdminOAuthConnectorAppDTO map: %v", err)
	}
	if adminMap["icon"] != DefaultSceneIcon || adminMap["color"] != DefaultBotAvatarColor {
		t.Fatalf("expected non-empty icon/color in AdminOAuthConnectorAppDTO JSON: %s", string(rawAdmin))
	}
	if adminMap["icon_url"] != wantURL || adminMap["icon_updated_at"] == nil {
		t.Fatalf("expected icon_url and icon_updated_at in AdminOAuthConnectorAppDTO JSON: %s", string(rawAdmin))
	}

	userDTO := UserOAuthConnectorItemDTO{
		AppID:         "app-123",
		SourceKey:     OAuthAppSourceKey("app-123"),
		Name:          "Linear",
		Icon:          DefaultSceneIcon,
		Color:         DefaultBotAvatarColor,
		IconURL:       wantURL,
		IconUpdatedAt: &ts,
		Status:        OAuthStatusConnected,
	}
	rawUser, err := json.Marshal(userDTO)
	if err != nil {
		t.Fatalf("marshal UserOAuthConnectorItemDTO: %v", err)
	}
	var userMap map[string]any
	if err := json.Unmarshal(rawUser, &userMap); err != nil {
		t.Fatalf("unmarshal UserOAuthConnectorItemDTO map: %v", err)
	}
	if userMap["icon"] != DefaultSceneIcon || userMap["color"] != DefaultBotAvatarColor || userMap["icon_url"] != wantURL {
		t.Fatalf("unexpected UserOAuthConnectorItemDTO JSON: %s", string(rawUser))
	}

	// Verify omitempty when no uploaded icon exists while icon & color remain present (iOS non-optional compatibility).
	userNoIconRaw, err := json.Marshal(UserOAuthConnectorItemDTO{
		AppID: "app-123",
		Name:  "Linear",
		Icon:  DefaultSceneIcon,
		Color: DefaultBotAvatarColor,
	})
	if err != nil {
		t.Fatalf("marshal UserOAuthConnectorItemDTO without icon: %v", err)
	}
	if strings.Contains(string(userNoIconRaw), "icon_url") || strings.Contains(string(userNoIconRaw), "icon_updated_at") {
		t.Fatalf("expected icon_url and icon_updated_at omitted when empty, got %s", string(userNoIconRaw))
	}
	if !strings.Contains(string(userNoIconRaw), `"icon":"spark"`) || !strings.Contains(string(userNoIconRaw), `"color":"graphite"`) {
		t.Fatalf("expected non-empty icon and color preserved for iOS compat, got %s", string(userNoIconRaw))
	}

	approvalRaw, err := json.Marshal(ToolApprovalDTO{
		ID:               "ap-1",
		Icon:             DefaultSceneIcon,
		Color:            DefaultBotAvatarColor,
		ConnectorIconURL: wantURL,
		UIMeta: map[string]any{
			"connector_icon":     DefaultSceneIcon,
			"connector_color":    DefaultBotAvatarColor,
			"connector_icon_url": wantURL,
		},
	})
	if err != nil {
		t.Fatalf("marshal ToolApprovalDTO: %v", err)
	}
	var decodedApproval ToolApprovalDTO
	if err := json.Unmarshal(approvalRaw, &decodedApproval); err != nil {
		t.Fatalf("unmarshal ToolApprovalDTO: %v", err)
	}
	if decodedApproval.ConnectorIconURL != wantURL {
		t.Fatalf("expected ConnectorIconURL=%q, got %q", wantURL, decodedApproval.ConnectorIconURL)
	}
}
