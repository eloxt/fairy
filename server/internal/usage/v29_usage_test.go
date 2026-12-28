package usage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV29_CallTypeTopicRouting_FirstClassBillingAndUserRedaction(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st)
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return now }

	if !isValidUsageCallType(store.CallTypeTopicRouting) {
		t.Fatal("expected CallTypeTopicRouting to be valid")
	}
	if grp := usageCallTypeToGroup(store.CallTypeTopicRouting); grp != protocol.CallGroupBackgroundMemory {
		t.Fatalf("expected CallTypeTopicRouting group=background_memory, got %q", grp)
	}

	price := &PriceSnapshot{
		InputMicros:  500_000,
		OutputMicros: 1_500_000,
	}
	if _, err := svc.RecordUsage(ctx, RecordInput{
		UserID:        "u-routing-1",
		CallType:      protocol.CallTypeChatMain,
		Provider:      string(protocol.ProviderOpenAICompat),
		ModelName:     "main-m",
		InputTokens:   1000,
		OutputTokens:  200,
		PriceSnapshot: price,
		CreatedAt:     now,
	}); err != nil {
		t.Fatalf("RecordUsage(chat_main): %v", err)
	}

	entry, err := svc.RecordUsage(ctx, RecordInput{
		UserID:        "u-routing-1",
		CallType:      store.CallTypeTopicRouting,
		Provider:      string(protocol.ProviderOpenAICompat),
		ModelName:     "qwen-turbo",
		InputTokens:   320,
		OutputTokens:  12,
		PriceSnapshot: price,
		CreatedAt:     now,
	})
	if err != nil {
		t.Fatalf("RecordUsage(topic_routing): %v", err)
	}
	if entry.CallType != store.CallTypeTopicRouting || entry.InputTokens != 320 || entry.OutputTokens != 12 || entry.CostUSDMicros <= 0 {
		t.Fatalf("unexpected topic_routing usage entry: %+v", entry)
	}

	userResp, err := svc.GetUserUsage(ctx, "u-routing-1")
	if err != nil {
		t.Fatalf("GetUserUsage: %v", err)
	}
	if userResp.Today.Background.RequestCount != 1 || userResp.Today.Background.InputTokens != 320 || userResp.Today.Background.OutputTokens != 12 {
		t.Fatalf("expected topic_routing aggregated under Today.Background, got %+v", userResp.Today)
	}
	if userResp.Today.Total.RequestCount != userResp.Today.ChatMain.RequestCount+userResp.Today.Background.RequestCount ||
		userResp.Today.Total.CostUSDMicros != userResp.Today.ChatMain.CostUSDMicros+userResp.Today.Background.CostUSDMicros {
		t.Fatalf("expected Total == ChatMain + Background, got %+v", userResp.Today)
	}

	rawJSON, err := json.Marshal(userResp)
	if err != nil {
		t.Fatalf("json.Marshal(userResp): %v", err)
	}
	if strings.Contains(string(rawJSON), "topic_routing") {
		t.Fatalf("ordinary user usage JSON must never expose topic_routing: %s", string(rawJSON))
	}
}

func TestV29_GetAdminUsage_ReconciliationWithTopicRouting(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return now }

	price := &PriceSnapshot{InputMicros: 1_000_000, OutputMicros: 2_000_000}
	records := []RecordInput{
		{UserID: "u-admin-v29", CallType: protocol.CallTypeChatMain, Provider: "openai_compat", ModelName: "main-m", InputTokens: 500, OutputTokens: 100, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-v29", CallType: protocol.CallTypeMemoryExtract, Provider: "openai_compat", ModelName: "ext-m", InputTokens: 300, OutputTokens: 50, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-v29", CallType: protocol.CallTypeContextCompact, Provider: "openai_compat", ModelName: "cmp-m", InputTokens: 400, OutputTokens: 60, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-v29", CallType: store.CallTypeMemorySleep, Provider: "openai_compat", ModelName: "slp-m", InputTokens: 150, OutputTokens: 30, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-v29", CallType: store.CallTypeMemoryRewrite, Provider: "openai_compat", ModelName: "rew-m", InputTokens: 200, OutputTokens: 40, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-v29", CallType: store.CallTypeTopicRouting, Provider: "openai_compat", ModelName: "rte-m", InputTokens: 250, OutputTokens: 15, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-v29", CallType: protocol.CallTypeMemoryEmbedding, Provider: "embedding", ModelName: "emb-m", InputTokens: 100, OutputTokens: 0, PriceSnapshot: price, CreatedAt: now},
		{UserID: "u-admin-v29", CallType: protocol.CallTypeScheduledRun, Provider: "openai_compat", ModelName: "sch-m", InputTokens: 350, OutputTokens: 70, PriceSnapshot: price, CreatedAt: now},
	}
	for _, in := range records {
		if _, err := svc.RecordUsage(ctx, in); err != nil {
			t.Fatalf("RecordUsage(%s): %v", in.CallType, err)
		}
	}

	// 1. Unfiltered GetAdminUsage: Total == sum(ByCallGroup) == sum(ByCallType),
	// and topic_routing appears under background_memory.
	allResp, err := svc.GetAdminUsage(ctx, AdminQuery{})
	if err != nil {
		t.Fatalf("GetAdminUsage(all): %v", err)
	}

	var grpReqs, grpIn, grpOut, grpCost int64
	for _, row := range allResp.ByCallGroup {
		grpReqs += row.Summary.RequestCount
		grpIn += row.Summary.InputTokens
		grpOut += row.Summary.OutputTokens
		grpCost += row.Summary.CostUSDMicros
	}
	if grpReqs != allResp.Total.RequestCount || grpIn != allResp.Total.InputTokens || grpOut != allResp.Total.OutputTokens || grpCost != allResp.Total.CostUSDMicros {
		t.Fatalf("sum(ByCallGroup) != Total: sum=(%d,%d,%d,%d) total=%+v", grpReqs, grpIn, grpOut, grpCost, allResp.Total)
	}

	var typeReqs, typeIn, typeOut, typeCost int64
	foundRouting := false
	for _, row := range allResp.ByCallType {
		typeReqs += row.Summary.RequestCount
		typeIn += row.Summary.InputTokens
		typeOut += row.Summary.OutputTokens
		typeCost += row.Summary.CostUSDMicros
		if row.CallType == store.CallTypeTopicRouting {
			foundRouting = true
			if row.Group != protocol.CallGroupBackgroundMemory || row.Summary.RequestCount != 1 || row.Summary.InputTokens != 250 || row.Summary.OutputTokens != 15 {
				t.Fatalf("unexpected topic_routing row: %+v", row)
			}
		}
	}
	if !foundRouting {
		t.Fatalf("expected topic_routing row in ByCallType, got %+v", allResp.ByCallType)
	}
	if typeReqs != allResp.Total.RequestCount || typeIn != allResp.Total.InputTokens || typeOut != allResp.Total.OutputTokens || typeCost != allResp.Total.CostUSDMicros {
		t.Fatalf("sum(ByCallType) != Total: sum=(%d,%d,%d,%d) total=%+v", typeReqs, typeIn, typeOut, typeCost, allResp.Total)
	}

	// 2. Filtered by background_memory: includes extract(300/50)+compact(400/60)+sleep(150/30)+rewrite(200/40)+routing(250/15).
	bgResp, err := svc.GetAdminUsage(ctx, AdminQuery{CallType: string(protocol.CallGroupBackgroundMemory)})
	if err != nil {
		t.Fatalf("GetAdminUsage(background_memory): %v", err)
	}
	if bgResp.Total.RequestCount != 5 || bgResp.Total.InputTokens != 1300 || bgResp.Total.OutputTokens != 195 {
		t.Fatalf("expected background_memory filter to include all 5 types including topic_routing, got %+v", bgResp.Total)
	}

	// 3. Filtered by topic_routing: returns exact topic_routing usage only.
	rtResp, err := svc.GetAdminUsage(ctx, AdminQuery{CallType: string(store.CallTypeTopicRouting)})
	if err != nil {
		t.Fatalf("GetAdminUsage(topic_routing): %v", err)
	}
	if rtResp.Total.RequestCount != 1 || rtResp.Total.InputTokens != 250 || rtResp.Total.OutputTokens != 15 {
		t.Fatalf("expected topic_routing filter to return exact routing usage, got %+v", rtResp.Total)
	}
}
