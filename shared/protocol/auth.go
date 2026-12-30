package protocol

import "time"

type UserRole string

const (
	RoleOwner UserRole = "owner"
	RoleAdmin UserRole = "admin"
	RoleUser  UserRole = "user"
)

func (r UserRole) IsAdmin() bool {
	return r == RoleOwner || r == RoleAdmin
}

type UserStatus string

const (
	UserStatusPending  UserStatus = "pending"
	UserStatusActive   UserStatus = "active"
	UserStatusRejected UserStatus = "rejected"
	UserStatusDisabled UserStatus = "disabled"
)

type DevicePlatform string

const (
	PlatformMacOS   DevicePlatform = "macos"
	PlatformWindows DevicePlatform = "windows"
	PlatformLinux   DevicePlatform = "linux"
	PlatformIOS     DevicePlatform = "ios"
	PlatformAndroid DevicePlatform = "android"
	PlatformWeb     DevicePlatform = "web"
	PlatformUnknown DevicePlatform = "unknown"
)

func NormalizePlatform(p DevicePlatform) DevicePlatform {
	switch p {
	case PlatformMacOS, PlatformWindows, PlatformLinux, PlatformIOS, PlatformAndroid, PlatformWeb:
		return p
	default:
		return PlatformUnknown
	}
}

const (
	MaxUserAvatarBytes     = 2 * 1024 * 1024
	MaxUserAvatarDimension = 4096
	MaxUserAvatarPixels    = 16 * 1024 * 1024
)

type UserDTO struct {
	ID              string     `json:"id"`
	Email           string     `json:"email"`
	Nickname        string     `json:"nickname"`
	SignupNote      string     `json:"signup_note,omitempty"`
	Role            UserRole   `json:"role"`
	Status          UserStatus `json:"status"`
	TokenVersion    int        `json:"token_version"`
	AvatarURL       string     `json:"avatar_url,omitempty"`
	AvatarUpdatedAt *time.Time `json:"avatar_updated_at,omitempty"`
	ReviewedBy      *string    `json:"reviewed_by,omitempty"`
	ReviewedAt      *time.Time `json:"reviewed_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type RegisterRequest struct {
	Email      string `json:"email"`
	Password   string `json:"password"`
	Nickname   string `json:"nickname"`
	SignupNote string `json:"signup_note,omitempty"`
}

type RegisterResponse struct {
	User UserDTO `json:"user"`
}

type LoginRequest struct {
	Email    string         `json:"email"`
	Password string         `json:"password"`
	DeviceID string         `json:"device_id,omitempty"`
	Platform DevicePlatform `json:"platform,omitempty"`
}

type AuthTokenResponse struct {
	AccessToken      string    `json:"access_token"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	User             UserDTO   `json:"user"`
}

type RefreshRequest struct {
	RefreshToken string         `json:"refresh_token"`
	DeviceID     string         `json:"device_id,omitempty"`
	Platform     DevicePlatform `json:"platform,omitempty"`
}

type LogoutRequest struct {
	RefreshToken string `json:"refresh_token,omitempty"`
	AllDevices   bool   `json:"all_devices,omitempty"`
}

type ResetPasswordRequest struct {
	Email       string `json:"email"`
	Code        string `json:"code"`
	NewPassword string `json:"new_password"`
}

type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

type ChangePasswordResponse struct {
	OK                   bool `json:"ok"`
	RevokedOtherSessions int  `json:"revoked_other_sessions"`
}

type MeResponse struct {
	User                      UserDTO `json:"user"`
	ActiveModelSupportsVision bool    `json:"active_model_supports_vision"`
}

// AdminHandoffResponse returns a short-lived one-time SSO code for launching /admin.
type AdminHandoffResponse struct {
	Code      string `json:"code"`
	ExpiresIn int    `json:"expires_in"`
}

// AdminExchangeRequest exchanges a one-time SSO code for a web admin session.
type AdminExchangeRequest struct {
	Code string `json:"code"`
}

// AdminExchangeResponse returns a memory-only Access JWT and user profile;
// the Refresh Token is issued exclusively via an HttpOnly SameSite=Strict cookie.
type AdminExchangeResponse struct {
	AccessToken     string    `json:"access_token"`
	AccessExpiresAt time.Time `json:"access_expires_at"`
	User            UserDTO   `json:"user"`
}
