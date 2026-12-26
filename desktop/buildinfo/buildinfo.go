package buildinfo

import "strings"

// Compile-time injected build and update channel metadata via -ldflags -X.
// Update settings intentionally default to empty strings (silent unconfigured degradation).
var (
	Version             = "dev"
	CommitSHA           = ""
	BuildTime           = ""
	UpdateFeedBaseURL   = ""
	UpdateChannel       = ""
	UpdateEd25519PubKey = ""

	// Optional aliases matching docs/arch/v2.5.md §5.1.4 if injected under alternate names.
	UpdateBaseURL   = ""
	UpdatePublicKey = ""
)

// DisplayVersion returns the user-facing version text ("dev" for dev builds, "v2.5.0" for semver releases).
func DisplayVersion() string {
	v := strings.TrimSpace(Version)
	if v == "" || v == "dev" {
		return "dev"
	}
	if strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}

// RawVersion returns the clean semver string without leading "v" (or "dev").
func RawVersion() string {
	v := strings.TrimSpace(Version)
	if v == "" || v == "dev" {
		return "dev"
	}
	return strings.TrimPrefix(v, "v")
}

func baseUpdateValues() (baseURL, channel, pubKey string) {
	baseURL = strings.TrimSpace(UpdateFeedBaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(UpdateBaseURL)
	}
	baseURL = strings.TrimRight(baseURL, "/")
	channel = strings.TrimSpace(UpdateChannel)
	pubKey = strings.TrimSpace(UpdateEd25519PubKey)
	if pubKey == "" {
		pubKey = strings.TrimSpace(UpdatePublicKey)
	}
	return baseURL, channel, pubKey
}

// UpdateConfig returns the active read-only update configuration.
// In standard release builds (!fairy_dev_update), environment variable overrides are physically excluded.
func UpdateConfig() (baseURL, channel, pubKey string, configured bool) {
	return effectiveUpdateConfig()
}

// AllowInsecureDevUpdateURL reports whether non-HTTPS update URLs (e.g. local http://127.0.0.1)
// are permitted. Always false in standard release builds (!fairy_dev_update).
func AllowInsecureDevUpdateURL() bool {
	return allowInsecureDevUpdateURL()
}
