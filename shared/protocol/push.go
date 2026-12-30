package protocol

// PushPlatform identifies a mobile push delivery platform.
type PushPlatform string

const (
	PushPlatformIOS     PushPlatform = "ios"
	PushPlatformAndroid PushPlatform = "android"
)

// PushEnvironment identifies sandbox vs production APNs/FCM routing.
type PushEnvironment string

const (
	PushEnvironmentSandbox    PushEnvironment = "sandbox"
	PushEnvironmentProduction PushEnvironment = "production"
)

// RegisterPushTokenRequest registers or refreshes a device push token for the authenticated session.
type RegisterPushTokenRequest struct {
	Platform          string `json:"platform"`                     // "ios" | "android"
	Environment       string `json:"environment,omitempty"`        // "sandbox" | "production" (default "production")
	PushToken         string `json:"push_token"`                   // 32..512 printable ASCII chars
	BundleID          string `json:"bundle_id,omitempty"`          // optional app bundle identifier
	QuietHoursEnabled bool   `json:"quiet_hours_enabled"`          // quiet hours toggle
	QuietStartHour    int    `json:"quiet_start_hour"`             // 0..23
	QuietEndHour      int    `json:"quiet_end_hour"`               // 0..23
	Timezone          string `json:"timezone,omitempty"`           // IANA timezone, default "UTC"
	Locale            string `json:"locale,omitempty"`             // optional BCP 47 locale normalized to "zh-CN" | "en"
}

// DeletePushTokenRequest deletes a specific push token owned by the authenticated user,
// or all tokens for the current session when PushToken is omitted.
type DeletePushTokenRequest struct {
	Platform  string `json:"platform,omitempty"`
	PushToken string `json:"push_token,omitempty"`
}

// PushTokenStatusResponse acknowledges push token registration without echoing the raw token.
type PushTokenStatusResponse struct {
	OK                bool   `json:"ok"`
	Platform          string `json:"platform,omitempty"`
	Environment       string `json:"environment,omitempty"`
	QuietHoursEnabled bool   `json:"quiet_hours_enabled"`
	QuietStartHour    int    `json:"quiet_start_hour"`
	QuietEndHour      int    `json:"quiet_end_hour"`
	Timezone          string `json:"timezone,omitempty"`
	Locale            string `json:"locale,omitempty"`
}
