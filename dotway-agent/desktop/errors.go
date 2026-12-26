package desktop

import (
	"errors"
	"fmt"
)

type ErrorCategory string

const (
	CategoryInvalidRequest         ErrorCategory = "INVALID_REQUEST"
	CategoryNotAuthorized          ErrorCategory = "NOT_AUTHORIZED"
	CategoryConsentRequired        ErrorCategory = "CONSENT_REQUIRED"
	CategoryScopeDenied            ErrorCategory = "SCOPE_DENIED"
	CategorySessionUnavailable     ErrorCategory = "SESSION_UNAVAILABLE"
	CategoryProtectedContent       ErrorCategory = "PROTECTED_CONTENT"
	CategoryUnsupportedTarget      ErrorCategory = "UNSUPPORTED_TARGET"
	CategoryTargetChanged          ErrorCategory = "TARGET_CHANGED"
	CategoryBackendUnavailable     ErrorCategory = "BACKEND_UNAVAILABLE"
	CategoryBackendFailed          ErrorCategory = "BACKEND_FAILED"
	CategoryFrameInvalid           ErrorCategory = "FRAME_INVALID"
	CategoryFrameNotFresh          ErrorCategory = "FRAME_NOT_FRESH"
	CategoryResourceLimit          ErrorCategory = "RESOURCE_LIMIT"
	CategoryDeadlineExceeded       ErrorCategory = "DEADLINE_EXCEEDED"
	CategoryCanceled               ErrorCategory = "CANCELED"
	CategoryStopped                ErrorCategory = "STOPPED"
	CategoryInputUnavailable       ErrorCategory = "INPUT_UNAVAILABLE"
	CategoryInputConflict          ErrorCategory = "INPUT_CONFLICT"
	CategoryInputBlockedBeforeSend ErrorCategory = "INPUT_BLOCKED_BEFORE_SEND"
	CategoryInputOutcomeUnknown    ErrorCategory = "INPUT_OUTCOME_UNKNOWN"
)

type Error struct {
	Category  ErrorCategory
	Message   string
	Retryable bool
	Cause     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return string(e.Category)
	}
	return fmt.Sprintf("%s: %s", e.Category, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

func Category(err error) ErrorCategory {
	var e *Error
	if errors.As(err, &e) {
		return e.Category
	}
	return CategoryBackendFailed
}

func Retryable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Retryable
}
