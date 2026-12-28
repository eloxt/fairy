package admin

import (
	"context"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV27CreateAndUpdateModel_APIFormatAndSupportsCachingDefaults(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, nil, nil, nil)

	// 1. Omitted SupportsCaching on known cache-capable model defaults to true; omitted APIFormat defaults to auto.
	m1, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "openai/gpt-5",
		DisplayName:     "GPT-5",
		SupportsTools:   true,
		IsEnabled:       true,
	})
	if err != nil {
		t.Fatalf("CreateModel m1: %v", err)
	}
	if !m1.SupportsCaching {
		t.Fatalf("expected omitted SupportsCaching on gpt-5 to default to true")
	}
	if m1.APIFormat != string(protocol.ModelAPIFormatAuto) {
		t.Fatalf("expected omitted APIFormat to default to auto, got %q", m1.APIFormat)
	}

	// 2. Explicit SupportsCaching=false overrides inference; explicit api_format=openai_responses persists.
	m2, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4.1",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIResponses),
		DisplayName:     "GPT-4.1 No Cache",
		SupportsCaching: protocol.BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateModel m2: %v", err)
	}
	if m2.SupportsCaching {
		t.Fatalf("expected explicit SupportsCaching=false to be respected")
	}
	if m2.APIFormat != string(protocol.ModelAPIFormatOpenAIResponses) {
		t.Fatalf("expected api_format=openai_responses, got %q", m2.APIFormat)
	}

	// 3. Invalid api_format rejected on create and update.
	if _, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o",
		APIFormat:       "bogus_format",
		DisplayName:     "Invalid",
	}); err == nil {
		t.Fatalf("expected error for invalid api_format on CreateModel")
	}

	badFmt := "invalid"
	if _, err := svc.UpdateModel(ctx, m2.ID, protocol.UpdateModelRequest{APIFormat: &badFmt}); err == nil {
		t.Fatalf("expected error for invalid api_format on UpdateModel")
	}

	chatFmt := string(protocol.ModelAPIFormatOpenAIChat)
	updated, err := svc.UpdateModel(ctx, m2.ID, protocol.UpdateModelRequest{APIFormat: &chatFmt})
	if err != nil {
		t.Fatalf("UpdateModel api_format: %v", err)
	}
	if updated.APIFormat != string(protocol.ModelAPIFormatOpenAIChat) {
		t.Fatalf("expected updated api_format=openai_chat, got %q", updated.APIFormat)
	}

	// 4. Verify default SupportsCaching inference across Anthropic, Gemini, DeepSeek, and unknown models.
	mAnth, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4-20250514",
		DisplayName:     "Claude Sonnet 4",
	})
	if err != nil || !mAnth.SupportsCaching {
		t.Fatalf("expected Anthropic Claude Sonnet 4 to default SupportsCaching=true, got %+v err=%v", mAnth, err)
	}

	mGem, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "gemini-2.5-pro",
		DisplayName:     "Gemini 2.5 Pro",
	})
	if err != nil || !mGem.SupportsCaching {
		t.Fatalf("expected Gemini 2.5 Pro to default SupportsCaching=true, got %+v err=%v", mGem, err)
	}

	mDeepSeek, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "deepseek/deepseek-chat",
		DisplayName:     "DeepSeek Chat",
	})
	if err != nil || !mDeepSeek.SupportsCaching {
		t.Fatalf("expected DeepSeek Chat to default SupportsCaching=true, got %+v err=%v", mDeepSeek, err)
	}

	mUnknown, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "custom-local-llm-7b",
		DisplayName:     "Custom Local",
	})
	if err != nil || mUnknown.SupportsCaching {
		t.Fatalf("expected unknown model to default SupportsCaching=false, got %+v err=%v", mUnknown, err)
	}

	mUnknownExplicit, err := svc.CreateModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "custom-local-llm-7b-cached",
		DisplayName:     "Custom Local Cached",
		SupportsCaching: protocol.BoolPtr(true),
	})
	if err != nil || !mUnknownExplicit.SupportsCaching {
		t.Fatalf("expected explicit SupportsCaching=true override to persist, got %+v err=%v", mUnknownExplicit, err)
	}
}
