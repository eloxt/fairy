package protocol

// ErrorCode defines stable machine-readable API error codes shared across server and clients.
type ErrorCode string

const (
	ErrBadRequest           ErrorCode = "ERR_BAD_REQUEST"
	ErrValidation           ErrorCode = "ERR_VALIDATION"
	ErrUnauthorized         ErrorCode = "ERR_UNAUTHORIZED"
	ErrForbidden            ErrorCode = "ERR_FORBIDDEN"
	ErrNotFound             ErrorCode = "ERR_NOT_FOUND"
	ErrConflict             ErrorCode = "ERR_CONFLICT"
	ErrRateLimited          ErrorCode = "ERR_RATE_LIMITED"
	ErrInternal             ErrorCode = "ERR_INTERNAL"
	ErrAccountPending       ErrorCode = "ERR_ACCOUNT_PENDING"
	ErrAccountDisabled      ErrorCode = "ERR_ACCOUNT_DISABLED"
	ErrAccountRejected      ErrorCode = "ERR_ACCOUNT_REJECTED"
	ErrInvalidCredentials   ErrorCode = "ERR_INVALID_CREDENTIALS"
	ErrEmailExists          ErrorCode = "ERR_EMAIL_EXISTS"
	ErrInvalidResetCode     ErrorCode = "ERR_INVALID_RESET_CODE"
	ErrModelDisabled        ErrorCode = "ERR_MODEL_DISABLED"
	ErrVisionNotSupported   ErrorCode = "ERR_VISION_NOT_SUPPORTED"
	ErrBotBusy              ErrorCode = "ERR_BOT_BUSY"
	ErrDefaultBotProtected  ErrorCode = "ERR_DEFAULT_BOT_PROTECTED"
	ErrMemoryBudgetExceeded ErrorCode = "ERR_MEMORY_BUDGET_EXCEEDED"
	ErrOAuthConfigRequired  ErrorCode = "ERR_OAUTH_CONFIG_REQUIRED"
)

// APIError is the structured error payload returned in APIResponse.
type APIError struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Details any       `json:"details,omitempty"`
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	return string(e.Code) + ": " + e.Message
}

// PageMeta holds optional pagination or cursor metadata.
type PageMeta struct {
	Total      int64  `json:"total,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
	HasMore    bool   `json:"has_more,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// APIResponse is the unified HTTP JSON envelope for Fairy V1 APIs.
type APIResponse[T any] struct {
	Data  T         `json:"data,omitempty"`
	Meta  *PageMeta `json:"meta,omitempty"`
	Error *APIError `json:"error,omitempty"`
}

// OK constructs a successful APIResponse.
func OK[T any](data T) APIResponse[T] {
	return APIResponse[T]{Data: data}
}

// OKWithMeta constructs a successful APIResponse with pagination metadata.
func OKWithMeta[T any](data T, meta *PageMeta) APIResponse[T] {
	return APIResponse[T]{Data: data, Meta: meta}
}

// Fail constructs an error APIResponse.
func Fail(code ErrorCode, message string, details any) APIResponse[any] {
	return APIResponse[any]{
		Error: &APIError{
			Code:    code,
			Message: message,
			Details: details,
		},
	}
}
