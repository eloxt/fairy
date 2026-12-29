package connector

import (
	"net/http"
	"time"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
)

// MCPSafetyOverride is strictly for automated unit/E2E tests pointing at custom resolvers or
// httptest servers. In production, this struct is left nil.
type MCPSafetyOverride struct {
	AllowInsecureHTTP         bool
	AllowPrivateForTests      bool
	ForceBlockPrivatePersonal bool
	HTTPClient                *http.Client
	Resolver                  ssrfguard.LookupNetIPFunc
}

type ServiceConfig struct {
	SecretKey                   string
	PublicBaseURL               string
	MobileUniversalLinkCallback string
	OAuthHTTPClient             *http.Client
	MCPSafetyOverride           *MCPSafetyOverride
	NowFn                       func() time.Time
}
