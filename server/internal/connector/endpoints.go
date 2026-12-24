package connector

import (
	"net/http"
	"time"
)

// Endpoints holds upstream OAuth and REST API base URLs for the curated built-in connectors.
// Defaults point to official Google, Notion, and GitHub production endpoints; tests can override
// individual fields to point at local httptest servers with zero external network access.
type Endpoints struct {
	GoogleAuthURL         string
	GoogleTokenURL        string
	GoogleUserInfoURL     string
	GoogleCalendarBaseURL string
	GoogleGmailBaseURL    string

	NotionAuthURL    string
	NotionTokenURL   string
	NotionAPIBaseURL string

	GitHubAuthURL    string
	GitHubTokenURL   string
	GitHubAPIBaseURL string
}

func DefaultEndpoints() Endpoints {
	return Endpoints{
		GoogleAuthURL:         "https://accounts.google.com/o/oauth2/v2/auth",
		GoogleTokenURL:        "https://oauth2.googleapis.com/token",
		GoogleUserInfoURL:     "https://www.googleapis.com/oauth2/v2/userinfo",
		GoogleCalendarBaseURL: "https://www.googleapis.com/calendar/v3",
		GoogleGmailBaseURL:    "https://gmail.googleapis.com/gmail/v1",

		NotionAuthURL:    "https://api.notion.com/v1/oauth/authorize",
		NotionTokenURL:   "https://api.notion.com/v1/oauth/token",
		NotionAPIBaseURL: "https://api.notion.com/v1",

		GitHubAuthURL:    "https://github.com/login/oauth/authorize",
		GitHubTokenURL:   "https://github.com/login/oauth/access_token",
		GitHubAPIBaseURL: "https://api.github.com",
	}
}

func (e Endpoints) withDefaults() Endpoints {
	def := DefaultEndpoints()
	if e.GoogleAuthURL == "" {
		e.GoogleAuthURL = def.GoogleAuthURL
	}
	if e.GoogleTokenURL == "" {
		e.GoogleTokenURL = def.GoogleTokenURL
	}
	if e.GoogleUserInfoURL == "" {
		e.GoogleUserInfoURL = def.GoogleUserInfoURL
	}
	if e.GoogleCalendarBaseURL == "" {
		e.GoogleCalendarBaseURL = def.GoogleCalendarBaseURL
	}
	if e.GoogleGmailBaseURL == "" {
		e.GoogleGmailBaseURL = def.GoogleGmailBaseURL
	}
	if e.NotionAuthURL == "" {
		e.NotionAuthURL = def.NotionAuthURL
	}
	if e.NotionTokenURL == "" {
		e.NotionTokenURL = def.NotionTokenURL
	}
	if e.NotionAPIBaseURL == "" {
		e.NotionAPIBaseURL = def.NotionAPIBaseURL
	}
	if e.GitHubAuthURL == "" {
		e.GitHubAuthURL = def.GitHubAuthURL
	}
	if e.GitHubTokenURL == "" {
		e.GitHubTokenURL = def.GitHubTokenURL
	}
	if e.GitHubAPIBaseURL == "" {
		e.GitHubAPIBaseURL = def.GitHubAPIBaseURL
	}
	return e
}

// MCPSafetyOverride is strictly for automated unit/E2E tests pointing at httptest loopback servers.
// In production, this struct is left zero-valued.
type MCPSafetyOverride struct {
	AllowInsecureHTTP       bool
	AllowPrivateForTests    bool
	ForceBlockPrivatePersonal bool // when true, personal MCP still enforces SSRF private-IP block even if AllowPrivateForTests is set
	HTTPClient              *http.Client
}

type ServiceConfig struct {
	SecretKey             string
	PublicBaseURL         string
	AllowPrivateSharedMCP bool
	AllowInsecureMCPInDev bool
	Endpoints             Endpoints
	OAuthHTTPClient       *http.Client
	MCPSafetyOverride     *MCPSafetyOverride
	NowFn                 func() time.Time
}
