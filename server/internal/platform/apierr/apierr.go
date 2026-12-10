// Package apierr defines the one error format of the Goom Cafe API.
//
// Every error response has this body, and nothing else, flat as the waiter
// app's contract has it (GOO-162):
//
//	{
//	  "code": "validation_failed",
//	  "message": "Some fields are not valid.",
//	  "request_id": "9f2c1e0a7b3d4c5e8f6a1b2c3d4e5f60",
//	  "fields": [{"field": "pin", "code": "too_short", "message": "PIN must be 4 digits."}],
//	  "details": {}
//	}
//
// The rules clients rely on:
//
//   - code is stable. Screens choose their own text (Amharic or English) from
//     the code. A code is never renamed or reused once it has shipped.
//   - message is plain English for developers and logs. Screens do not show it.
//   - request_id is the same ID as the X-Request-ID header and the log line.
//   - fields is present only for validation errors.
//   - details is present only for the codes whose contract says so.
//   - 401 is only ever signed_out: a phone that gets it signs out. A wrong
//     password or PIN is a 400 with its own code.
//
// Handlers return an *Error. Anything else they return becomes
// internal_error, and its text never reaches the client.
package apierr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Code is the stable, machine-readable name of an error.
type Code string

// The general codes. Features add their own (for example
// receipt_already_used) in the API contract, next to the endpoint that
// returns them.
const (
	CodeBadRequest           Code = "bad_request"
	CodeInvalidJSON          Code = "invalid_json"
	CodeValidationFailed     Code = "validation_failed"
	CodeSignedOut            Code = "signed_out"
	CodeForbidden            Code = "forbidden"
	CodeNotFound             Code = "not_found"
	CodeMethodNotAllowed     Code = "method_not_allowed"
	CodeConflict             Code = "conflict"
	CodeBodyTooLarge         Code = "body_too_large"
	CodeUnsupportedMediaType Code = "unsupported_media_type"
	CodeRateLimited          Code = "rate_limited"
	CodeInternal             Code = "internal_error"
	CodeUnavailable          Code = "unavailable"
	CodeTimeout              Code = "timeout"
	// CodeClientClosed is only ever logged: the client that would read it
	// has gone away.
	CodeClientClosed Code = "client_closed"
)

// StatusClientClosed is the status logged when the client goes away before
// the answer. It is not a standard HTTP status and is never read by anyone.
const StatusClientClosed = 499

// Field is one invalid field of a request.
type Field struct {
	// Field is the JSON name of the field, with dots for nesting: "items.0.size".
	Field string `json:"field"`
	// Code is stable, like the error code: "required", "too_short", "unknown_option".
	Code string `json:"code"`
	// Message is plain English for developers.
	Message string `json:"message"`
}

// Error is an error the client is allowed to see.
type Error struct {
	Status  int
	Code    Code
	Message string
	Fields  []Field
	Details map[string]any
	// Header holds response headers that belong to the error, such as
	// Retry-After and Allow.
	Header http.Header

	cause error
}

// Error implements the error interface. The text is for logs, not clients.
func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap returns the internal cause. It is logged and never sent.
func (e *Error) Unwrap() error { return e.cause }

// Cause returns the internal cause, or nil.
func (e *Error) Cause() error { return e.cause }

// WithCause returns a copy of e that remembers the internal reason.
func (e *Error) WithCause(cause error) *Error {
	c := *e
	c.cause = cause
	return &c
}

// WithFields returns a copy of e with the invalid fields attached.
func (e *Error) WithFields(fields ...Field) *Error {
	c := *e
	c.Fields = append([]Field(nil), fields...)
	return &c
}

// WithDetails returns a copy of e with extra data for the client. Use it only
// for codes whose contract describes the details.
func (e *Error) WithDetails(details map[string]any) *Error {
	c := *e
	c.Details = details
	return &c
}

// WithHeader returns a copy of e that sets a response header.
func (e *Error) WithHeader(key, value string) *Error {
	c := *e
	c.Header = e.Header.Clone()
	if c.Header == nil {
		c.Header = http.Header{}
	}
	c.Header.Set(key, value)
	return &c
}

// New builds an error with a feature's own code.
func New(status int, code Code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// BadRequest: the request cannot be understood.
func BadRequest(message string) *Error {
	return New(http.StatusBadRequest, CodeBadRequest, message)
}

// InvalidJSON: the body is not the JSON the endpoint expects.
func InvalidJSON(message string) *Error {
	return New(http.StatusBadRequest, CodeInvalidJSON, message)
}

// Validation: the request is well formed but some fields are not valid.
func Validation(fields ...Field) *Error {
	return New(http.StatusUnprocessableEntity, CodeValidationFailed, "Some fields are not valid.").WithFields(fields...)
}

// SignedOut: not signed in, or the sign-in is no longer valid. The phone
// signs out. It is the only 401.
func SignedOut(message string) *Error {
	return New(http.StatusUnauthorized, CodeSignedOut, message)
}

// Forbidden: logged in, but this role or branch may not do it.
func Forbidden(message string) *Error {
	return New(http.StatusForbidden, CodeForbidden, message)
}

// NotFound: no such thing, or not one this caller may see.
func NotFound(message string) *Error {
	return New(http.StatusNotFound, CodeNotFound, message)
}

// MethodNotAllowed: the path exists, the method does not.
func MethodNotAllowed(allow string) *Error {
	e := New(http.StatusMethodNotAllowed, CodeMethodNotAllowed, "This method is not allowed here.")
	if allow != "" {
		e = e.WithHeader("Allow", allow)
	}
	return e
}

// Conflict: the request is valid but the current state refuses it. Pass a
// feature code such as "receipt_already_used"; an empty code means "conflict".
func Conflict(code Code, message string) *Error {
	if code == "" {
		code = CodeConflict
	}
	return New(http.StatusConflict, code, message)
}

// BodyTooLarge: the request body is over the limit, given in bytes.
func BodyTooLarge(limit int64) *Error {
	return New(http.StatusRequestEntityTooLarge, CodeBodyTooLarge,
		fmt.Sprintf("The request body is larger than %d bytes.", limit))
}

// UnsupportedMediaType: the body is not sent as application/json.
func UnsupportedMediaType() *Error {
	return New(http.StatusUnsupportedMediaType, CodeUnsupportedMediaType,
		"Send the body as Content-Type: application/json.")
}

// RateLimited: too many requests. The client may try again after retryAfter.
func RateLimited(retryAfter time.Duration) *Error {
	e := New(http.StatusTooManyRequests, CodeRateLimited, "Too many requests. Try again shortly.")
	if retryAfter > 0 {
		secs := int((retryAfter + time.Second - 1) / time.Second)
		e = e.WithHeader("Retry-After", strconv.Itoa(secs))
	}
	return e
}

// Internal: something failed on the server. The cause is logged, never sent.
func Internal(cause error) *Error {
	return New(http.StatusInternalServerError, CodeInternal, "Something went wrong on the server.").WithCause(cause)
}

// Unavailable: a part the request needs is down for now.
func Unavailable(message string) *Error {
	return New(http.StatusServiceUnavailable, CodeUnavailable, message)
}

// Timeout: the server gave up waiting. The client may try again.
func Timeout() *Error {
	return New(http.StatusServiceUnavailable, CodeTimeout, "The request took too long. Try again.")
}

// From turns any error into the *Error to send. An *Error anywhere in the
// chain is used as it is. A deadline becomes timeout. Everything else becomes
// internal_error with the original kept as the cause.
func From(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return Timeout().WithCause(err)
	case errors.Is(err, context.Canceled):
		return New(StatusClientClosed, CodeClientClosed, "The client closed the request.").WithCause(err)
	}
	return Internal(err)
}

// Body is the JSON document of every error response.
type Body struct {
	Code      Code           `json:"code"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id,omitempty"`
	Fields    []Field        `json:"fields,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
}

// Body returns the JSON document for e.
func (e *Error) Body(requestID string) Body {
	return Body{
		Code:      e.Code,
		Message:   e.Message,
		RequestID: requestID,
		Fields:    e.Fields,
		Details:   e.Details,
	}
}
