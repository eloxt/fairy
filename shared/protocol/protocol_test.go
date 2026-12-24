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
