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

func TestV28_GetAdminUsage_IncludesCallTypeMemoryRewrite(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return now }

	// Record chat_main, memory_extract, and memory_rewrite entries.
	price := &PriceSnapshot{InputMicros: 1_000_000, OutputMicros: 2_000_000}
	for _, in := range []RecordInput{
		{UserID: "u-admin-1", CallType: protocol.CallTypeChatMain, Provider: "openai_compat", ModelName: "main-m", InputTokens: 500, OutputTokens: 100, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-1", CallType: protocol.CallTypeMemoryExtract, Provider: "openai_compat", ModelName: "ext-m", InputTokens: 300, OutputTokens: 50, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-1", CallType: store.CallTypeMemoryRewrite, Provider: "openai_compat", ModelName: "rew-m", InputTokens: 200, OutputTokens: 40, PriceSnapshot: price, CreatedAt: now},
	} {
		if _, err := svc.RecordUsage(ctx, in); err != nil {
			t.Fatalf("RecordUsage(%s): %v", in.CallType, err)
		}
	}

	// 1. Unfiltered GetAdminUsage: sum(ByCallType) MUST equal Total, and memory_rewrite row is present.
	allResp, err := svc.GetAdminUsage(ctx, AdminQuery{})
	if err != nil {
		t.Fatalf("GetAdminUsage(all): %v", err)
	}
	var sumReqs, sumIn, sumOut, sumCost int64
	foundRewrite := false
	for _, row := range allResp.ByCallType {
		sumReqs += row.Summary.RequestCount
		sumIn += row.Summary.InputTokens
		sumOut += row.Summary.OutputTokens
		sumCost += row.Summary.CostUSDMicros
		if row.CallType == store.CallTypeMemoryRewrite {
			foundRewrite = true
			if row.Group != protocol.CallGroupBackgroundMemory || row.Summary.RequestCount != 1 || row.Summary.InputTokens != 200 || row.Summary.OutputTokens != 40 {
				t.Fatalf("unexpected memory_rewrite row: %+v", row)
			}
		}
	}
	if !foundRewrite {
		t.Fatalf("expected memory_rewrite row in ByCallType, got %+v", allResp.ByCallType)
	}
	if sumReqs != allResp.Total.RequestCount || sumIn != allResp.Total.InputTokens || sumOut != allResp.Total.OutputTokens || sumCost != allResp.Total.CostUSDMicros {
		t.Fatalf("sum(ByCallType) != Total: sum=(%d,%d,%d,%d) total=%+v", sumReqs, sumIn, sumOut, sumCost, allResp.Total)
	}

	// 2. Filtered by CallGroupBackgroundMemory -> includes memory_extract + memory_rewrite.
	bgResp, err := svc.GetAdminUsage(ctx, AdminQuery{CallType: string(protocol.CallGroupBackgroundMemory)})
	if err != nil {
		t.Fatalf("GetAdminUsage(background_memory): %v", err)
	}
	if bgResp.Total.RequestCount != 2 || bgResp.Total.InputTokens != 500 || bgResp.Total.OutputTokens != 90 {
		t.Fatalf("expected background_memory filter to include memory_extract+memory_rewrite, got %+v", bgResp.Total)
	}

	// 3. Filtered by CallTypeMemoryRewrite -> returns exact rewrite usage only.
	rewResp, err := svc.GetAdminUsage(ctx, AdminQuery{CallType: string(store.CallTypeMemoryRewrite)})
	if err != nil {
		t.Fatalf("GetAdminUsage(memory_rewrite): %v", err)
	}
	if rewResp.Total.RequestCount != 1 || rewResp.Total.InputTokens != 200 || rewResp.Total.OutputTokens != 40 {
		t.Fatalf("expected memory_rewrite filter to return exact rewrite usage, got %+v", rewResp.Total)
	}
}
