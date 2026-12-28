//go:build fairy_dev_update

package buildinfo

import (
	"os"
	"strings"
)

func effectiveUpdateConfig() (baseURL, channel, pubKey string, configured bool) {
	baseURL, channel, pubKey = baseUpdateValues()
	if v := strings.TrimSpace(os.Getenv("FAIRY_DEV_UPDATE_BASE_URL")); v != "" {
		baseURL = strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("FAIRY_DEV_UPDATE_CHANNEL")); v != "" {
		channel = v
	}
	if v := strings.TrimSpace(os.Getenv("FAIRY_DEV_UPDATE_PUBKEY")); v != "" {
		pubKey = v
	}
	if channel == "" && baseURL != "" {
		channel = "stable"
	}
	return baseURL, channel, pubKey, baseURL != "" && pubKey != ""
}

func allowInsecureDevUpdateURL() bool {
	return true
}
