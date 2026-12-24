package protocol

import (
	"encoding/json"
	"math"
	"testing"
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
	if len(ValidBotAvatarIcons) != 16 {
		t.Fatalf("expected 16 valid bot avatar icons, got %d", len(ValidBotAvatarIcons))
	}
	if len(ValidBotAvatarColors) != 11 {
		t.Fatalf("expected 11 valid bot avatar colors, got %d", len(ValidBotAvatarColors))
	}

	for _, icon := range ValidBotAvatarIcons {
		if got := NormalizeBotAvatarIcon(icon); got != icon {
			t.Fatalf("NormalizeBotAvatarIcon(%q) = %q, want %q", icon, got, icon)
		}
		if got := NormalizeBotAvatarIcon("  " + icon + "  "); got != icon {
			t.Fatalf("NormalizeBotAvatarIcon trimmed(%q) = %q, want %q", icon, got, icon)
		}
	}

	iconCases := []struct {
		in   string
		want string
	}{
		{"", DefaultBotAvatarIcon},
		{"sparkles", "spark"},
		{"SPARKLES", "spark"},
		{"TERMINAL", "terminal"},
		{"🤖", DefaultBotAvatarIcon},
		{"F", DefaultBotAvatarIcon},
		{"unknown-icon", DefaultBotAvatarIcon},
	}
	for _, tc := range iconCases {
		if got := NormalizeBotAvatarIcon(tc.in); got != tc.want {
			t.Fatalf("NormalizeBotAvatarIcon(%q) = %q, want %q", tc.in, got, tc.want)
		}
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
		// Case-insensitive and nearest hex fallback
		{"#1d84ff", "sky"},
		{"#1E80FA", "sky"},
		{"#FF0022", "coral"},
		{"#111111", "graphite"},
		// Unknown strings fall back to emerald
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
	if m["avatar_icon"] != "spark" || m["avatar_color"] != "emerald" {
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
