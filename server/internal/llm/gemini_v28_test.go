package llm

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestV28_GeminiTransportURLError_SanitizesAPIKey(t *testing.T) {
	const secretKey = "AIzaSySECRET_LEAK_TEST_999"
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  r.Method,
				URL: r.URL.String(),
				Err: errors.New("dial tcp 127.0.0.1:443: connect: connection refused"),
			}
		}),
	}

	// 1. GeminiProvider.Stream must never leak ?key= in returned *url.Error.
	prov := NewGeminiProvider(client)
	_, err := prov.Stream(context.Background(), StreamRequest{
		Model: store.Model{
			Provider:        protocol.ProviderGemini,
			ProviderModelID: "gemini-2.5-flash",
			APIKeyRef:       secretKey,
		},
		Messages: []ChatMessage{{Role: RoleUser, Content: "hello"}},
	})
	if err == nil {
		t.Fatal("expected Stream error")
	}
	if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "key=") {
		t.Fatalf("GeminiProvider.Stream leaked API key in transport error: %q", err.Error())
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		t.Fatalf("expected *url.Error chain preserved, got %T: %v", err, err)
	}

	// 2. GeminiEmbedder.Embed must never leak ?key= in returned *url.Error.
	emb := NewGeminiEmbedder(client)
	_, err = emb.Embed(context.Background(), EmbedRequest{
		Config: protocol.EmbeddingModelConfig{
			Provider:        protocol.ProviderGemini,
			ProviderModelID: "text-embedding-004",
			APIKeyRef:       secretKey,
		},
		Texts: []string{"hello"},
	})
	if err == nil {
		t.Fatal("expected Embed error")
	}
	if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "key=") {
		t.Fatalf("GeminiEmbedder.Embed leaked API key in transport error: %q", err.Error())
	}
	if !errors.As(err, &ue) {
		t.Fatalf("expected *url.Error chain preserved for embedder, got %T: %v", err, err)
	}
}
