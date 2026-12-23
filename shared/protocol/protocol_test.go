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
