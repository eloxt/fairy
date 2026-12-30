package store

import "time"

// UserPushToken represents a registered mobile push notification device token bound to a user session.
type UserPushToken struct {
	ID                string
	UserID            string
	SessionID         string
	DeviceID          string
	Platform          string // "ios" | "android"
	Environment       string // "sandbox" | "production"
	PushToken         string
	BundleID          string
	QuietHoursEnabled bool
	QuietStartHour    int
	QuietEndHour      int
	Timezone          string
	Locale            string // "", "zh-CN", or "en"
	CreatedAt         time.Time
	UpdatedAt         time.Time
}
