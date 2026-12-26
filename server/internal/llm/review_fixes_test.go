package llm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// [B-P1-2] Verify deep nesting (>32), cyclic maps, non-string enum stripping on Gemini,
// and recursive sanitization inside chosen anyOf/oneOf/allOf branches.
func TestReviewFix_B_P1_2_SchemaSanitizeDepthCycleAndTypedEnum(t *testing.T) {
	// 1. 50-level nested schema must not panic or stack overflow on Gemini or OpenAI.
	deep := map[string]any{"type": "string"}
	for i := 0; i < 50; i++ {
		deep = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"nested": deep,
			},
		}
	}
	if outG := SanitizeSchemaForGemini(deep); outG == nil {
		t.Fatalf("expected non-nil Gemini sanitized deep schema")
	}
	if outO := SanitizeSchemaForOpenAI(deep); outO == nil {
		t.Fatalf("expected non-nil OpenAI sanitized deep schema")
	}

	// 2. Cyclic self-referencing map must terminate safely at maxSchemaDepth without stack overflow.
	cyclic := map[string]any{"type": "object"}
	cyclic["properties"] = map[string]any{"self": cyclic}
	if outG := SanitizeSchemaForGemini(cyclic); outG == nil {
		t.Fatalf("expected non-nil Gemini sanitized cyclic schema")
	}
	if outO := SanitizeSchemaForOpenAI(cyclic); outO == nil {
		t.Fatalf("expected non-nil OpenAI sanitized cyclic schema")
	}

	// 3. Gemini non-string enum must strip `enum` and append `Allowed values: ...` to `description`.
	intEnumSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"priority": map[string]any{
				"type":        "integer",
				"enum":        []any{1, 2, 3},
				"description": "Task priority",
			},
			"nested_union": map[string]any{
				"anyOf": []any{
					map[string]any{"type": "null"},
					map[string]any{
						"anyOf": []any{
							map[string]any{"const": "fast", "description": "Fast mode"},
						},
					},
				},
			},
		},
	}
	sanG := SanitizeSchemaForGemini(intEnumSchema)
	props, _ := sanG["properties"].(map[string]any)
	prio, _ := props["priority"].(map[string]any)
	if _, hasEnum := prio["enum"]; hasEnum {
		t.Fatalf("expected Gemini integer enum stripped, got %#v", prio)
	}
	desc, _ := prio["description"].(string)
	if !strings.Contains(desc, "Allowed values: 1, 2, 3") {
		t.Fatalf("expected integer enum values appended to description, got %q", desc)
	}

	// 4. Nested anyOf -> const must be recursively flattened & sanitized (no leftover anyOf or const).
	nu, _ := props["nested_union"].(map[string]any)
	if _, hasAnyOf := nu["anyOf"]; hasAnyOf {
		t.Fatalf("expected nested anyOf flattened, got %#v", nu)
	}
	if _, hasConst := nu["const"]; hasConst {
		t.Fatalf("expected const converted inside chosen anyOf branch, got %#v", nu)
	}
	rawJSON, _ := json.Marshal(nu)
	if !strings.Contains(string(rawJSON), `"fast"`) {
		t.Fatalf("expected chosen anyOf const value preserved as enum, got %s", string(rawJSON))
	}
}

type combinedRetryMockProvider struct {
	mode     string // "sync" or "sse"
	attempts atomic.Int32
}

func (p *combinedRetryMockProvider) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	n := p.attempts.Add(1)
	if n == 1 {
		if req.DisableCacheControl {
			return nil, errors.New("expected cache_control enabled on attempt 1")
		}
		if p.mode == "sync" {
			return nil, ErrCacheControlUnsupported
		}
		ch := make(chan StreamChunk, 1)
		ch <- StreamChunk{Err: ErrCacheControlUnsupported}
		close(ch)
		return ch, nil
	}
	if n == 2 {
		if !req.DisableCacheControl {
			return nil, errors.New("expected DisableCacheControl=true on attempt 2")
		}
		if !HasImageInput(req.Messages) {
			return nil, errors.New("expected images still present on attempt 2")
		}
		imgErr := errors.New("model does not support image input")
		if p.mode == "sync" {
			return nil, imgErr
		}
		ch := make(chan StreamChunk, 1)
		ch <- StreamChunk{Err: imgErr}
		close(ch)
		return ch, nil
	}
	// Attempt 3: both downgraded.
	if !req.DisableCacheControl || HasImageInput(req.Messages) {
		return nil, errors.New("expected both cache_control disabled and images stripped on attempt 3")
	}
	ch := make(chan StreamChunk, 2)
	ch <- StreamChunk{Delta: "recovered-ok"}
	ch <- StreamChunk{Done: true}
	close(ch)
	return ch, nil
}

// [B-P2-5] Verify Router.Stream allows independent 1x cache_control downgrade AND 1x image-strip retry
// in the same request (<= 2 retries total), for both synchronous and first-chunk SSE errors.
func TestReviewFix_B_P2_5_RouterStreamCombinedCacheAndImageRetry(t *testing.T) {
	for _, mode := range []string{"sync", "sse"} {
		t.Run(mode, func(t *testing.T) {
			mock := &combinedRetryMockProvider{mode: mode}
			router := NewRouter(nil, nil, nil)
			router.RegisterProvider(protocol.ProviderAnthropic, mock)

			ch, err := router.Stream(context.Background(), StreamRequest{
				Model: store.Model{
					Provider:        protocol.ProviderAnthropic,
					ProviderModelID: "claude-test",
					SupportsCaching: true,
					SupportsVision:  true,
				},
				Messages: []ChatMessage{
					{
						Role: RoleUser,
						Parts: []ContentPart{
							{Type: ContentPartText, Text: "describe"},
							{Type: ContentPartImage, MIMEType: "image/png", Data: []byte{0x89, 0x50, 0x4E, 0x47}},
						},
					},
				},
			})
			if err != nil {
				t.Fatalf("expected combined retry recovery, got err=%v", err)
			}
			var got strings.Builder
			for chunk := range ch {
				if chunk.Err != nil {
					t.Fatalf("unexpected chunk err: %v", chunk.Err)
				}
				got.WriteString(chunk.Delta)
			}
			if got.String() != "recovered-ok" {
				t.Fatalf("expected 'recovered-ok', got %q", got.String())
			}
			if mock.attempts.Load() != 3 {
				t.Fatalf("expected 3 attempts (initial + cache retry + image retry), got %d", mock.attempts.Load())
			}
		})
	}
}
