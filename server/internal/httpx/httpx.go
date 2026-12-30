package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/eloxt/fairy/shared/protocol"
)

// AppError represents a structured HTTP error carrying a protocol.ErrorCode.
type AppError struct {
	HTTPStatus int
	Code       protocol.ErrorCode
	Message    string
	Details    any
	Err        error
}

func (e *AppError) Error() string {
	if e.Err != nil {
		return string(e.Code) + ": " + e.Message + " (" + e.Err.Error() + ")"
	}
	return string(e.Code) + ": " + e.Message
}

func (e *AppError) Unwrap() error {
	return e.Err
}

func NewError(status int, code protocol.ErrorCode, msg string) *AppError {
	return &AppError{HTTPStatus: status, Code: code, Message: msg}
}

func NewErrorWithDetails(status int, code protocol.ErrorCode, msg string, details any) *AppError {
	return &AppError{HTTPStatus: status, Code: code, Message: msg, Details: details}
}

func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func WriteOK[T any](w http.ResponseWriter, status int, data T) {
	WriteJSON(w, status, protocol.OK(data))
}

func WriteError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var appErr *AppError
	if errors.As(err, &appErr) {
		WriteJSON(w, appErr.HTTPStatus, protocol.Fail(appErr.Code, appErr.Message, appErr.Details))
		return
	}
	slog.Error("unhandled internal error", "error", err)
	WriteJSON(w, http.StatusInternalServerError, protocol.Fail(protocol.ErrInternal, "internal server error", nil))
}

func DecodeJSON(r *http.Request, dst any) error {
	return DecodeJSONWithLimit(r, dst, 2<<20)
}

func DecodeJSONWithLimit(r *http.Request, dst any, maxBytes int64) error {
	if r.Body == nil {
		return NewError(http.StatusBadRequest, protocol.ErrBadRequest, "request body is required")
	}
	if maxBytes <= 0 {
		maxBytes = 2 << 20
	}
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return NewError(http.StatusBadRequest, protocol.ErrBadRequest, "request body cannot be empty")
		}
		return NewError(http.StatusBadRequest, protocol.ErrBadRequest, "invalid JSON payload: "+err.Error())
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return NewError(http.StatusBadRequest, protocol.ErrBadRequest, "unexpected trailing content in JSON body")
	}
	return nil
}

// DecodeOptionalJSON decodes a JSON body when present, allowing an empty body to leave dst at its zero value.
func DecodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return NewError(http.StatusBadRequest, protocol.ErrBadRequest, "invalid JSON payload: "+err.Error())
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return NewError(http.StatusBadRequest, protocol.ErrBadRequest, "unexpected trailing content in JSON body")
	}
	return nil
}

func CORS(allowOrigin string, next http.Handler) http.Handler {
	if allowOrigin == "" {
		allowOrigin = "*"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", allowOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Accept-Language, Authorization, Content-Type, If-None-Match, Last-Event-ID, X-Request-ID, X-Fairy-Timezone")
		w.Header().Set("Access-Control-Expose-Headers", "ETag")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered in http handler", "panic", rec, "path", r.URL.Path)
				WriteJSON(w, http.StatusInternalServerError, protocol.Fail(protocol.ErrInternal, "internal server error", nil))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
