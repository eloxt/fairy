package usage

import (
	"context"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV28_CallTypeMemoryRewrite_FirstClassBillingAndSummary(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st)
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return now }

	if !isValidUsageCallType(store.CallTypeMemoryRewrite) {
		t.Fatal("expected CallTypeMemoryRewrite to be valid")
	}
	if grp := usageCallTypeToGroup(store.CallTypeMemoryRewrite); grp != protocol.CallGroupBackgroundMemory {
		t.Fatalf("expected CallTypeMemoryRewrite group=background_memory, got %q", grp)
	}

	entry, err := svc.RecordUsage(ctx, RecordInput{
		UserID:       "u-rewrite-1",
		CallType:     store.CallTypeMemoryRewrite,
		Provider:     string(protocol.ProviderOpenAICompat),
		ModelName:    "qwen-turbo",
		InputTokens:  200,
		OutputTokens: 40,
		PriceSnapshot: &PriceSnapshot{
			InputMicros:  500_000,
			OutputMicros: 1_500_000,
		},
		CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("RecordUsage(memory_rewrite): %v", err)
	}
	if entry.CallType != store.CallTypeMemoryRewrite || entry.InputTokens != 200 || entry.OutputTokens != 40 || entry.CostUSDMicros <= 0 {
		t.Fatalf("unexpected usage entry: %+v", entry)
	}

	summary, err := svc.GetUserUsage(ctx, "u-rewrite-1")
	if err != nil {
		t.Fatalf("GetUserUsage: %v", err)
	}
	if summary.Today.Background.RequestCount != 1 || summary.Today.Background.InputTokens != 200 || summary.Today.Total.RequestCount != 1 {
		t.Fatalf("expected memory_rewrite aggregated under Today.Background, got %+v", summary.Today)
	}
}
