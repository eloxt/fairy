package modelcatalog

import (
	"strings"

	"github.com/eloxt/fairy/shared/protocol"
)

// InferDefaultSupportsCaching delegates to protocol.InferDefaultSupportsCaching as the single source of truth.
func InferDefaultSupportsCaching(provider protocol.ModelProvider, providerModelID string) bool {
	return protocol.InferDefaultSupportsCaching(provider, providerModelID)
}

func catalogProviderToModelProvider(catalogProvider string) protocol.ModelProvider {
	switch strings.ToLower(strings.TrimSpace(catalogProvider)) {
	case "anthropic":
		return protocol.ProviderAnthropic
	case "google", "google-vertex":
		return protocol.ProviderGemini
	default:
		return protocol.ProviderOpenAICompat
	}
}
