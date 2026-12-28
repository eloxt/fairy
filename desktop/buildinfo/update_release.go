//go:build !fairy_dev_update

package buildinfo

func effectiveUpdateConfig() (baseURL, channel, pubKey string, configured bool) {
	baseURL, channel, pubKey = baseUpdateValues()
	if channel == "" && baseURL != "" {
		channel = "stable"
	}
	return baseURL, channel, pubKey, baseURL != "" && pubKey != ""
}

func allowInsecureDevUpdateURL() bool {
	return false
}
