// Package apperr defines domain errors and their Connect code mapping.
package apperr

import (
	"errors"

	"connectrpc.com/connect"
)

type Code string

const (
	CodeNotFound       Code = "not_found"
	CodeForbidden      Code = "forbidden"
	CodeInvalid        Code = "invalid_argument"
	CodeConflict       Code = "conflict"
	CodeUnauthenticated Code = "unauthenticated"
	CodeInternal       Code = "internal"
	CodeTooLarge       Code = "too_large"
	CodeUnavailable    Code = "unavailable"
)

type Error struct {
	Code    Code
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

func New(code Code, msg string) *Error { return &Error{Code: code, Message: msg} }

func Wrap(code Code, msg string, err error) *Error {
	return &Error{Code: code, Message: msg, Err: err}
}

func NotFound(msg string) *Error       { return New(CodeNotFound, msg) }
func Forbidden(msg string) *Error      { return New(CodeForbidden, msg) }
func Invalid(msg string) *Error        { return New(CodeInvalid, msg) }
func Conflict(msg string) *Error       { return New(CodeConflict, msg) }
func TooLarge(msg string) *Error       { return New(CodeTooLarge, msg) }
func Unavailable(msg string) *Error    { return New(CodeUnavailable, msg) }
func Internal(msg string, err error) *Error { return Wrap(CodeInternal, msg, err) }

func CodeOf(err error) Code {
	var ae *Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return CodeInternal
}

func ConnectCode(err error) connect.Code {
	var ae *Error
	if errors.As(err, &ae) {
		switch ae.Code {
		case CodeNotFound:
			return connect.CodeNotFound
		case CodeForbidden:
			return connect.CodePermissionDenied
		case CodeInvalid:
			return connect.CodeInvalidArgument
		case CodeConflict:
			return connect.CodeAlreadyExists
		case CodeUnauthenticated:
			return connect.CodeUnauthenticated
		case CodeTooLarge:
			return connect.CodeResourceExhausted
		case CodeUnavailable:
			return connect.CodeUnavailable
		default:
			return connect.CodeInternal
		}
	}
	return connect.CodeInternal
}

// ToConnect converts a domain error into a Connect error with the right code.
func ToConnect(err error) error {
	if err == nil {
		return nil
	}
	return connect.NewError(ConnectCode(err), err)
}
