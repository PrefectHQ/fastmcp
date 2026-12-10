package fastmcp

import (
	"errors"
	"fmt"
)

// An Error is a handler error whose message the client always sees, even
// when the server was built with [WithMaskErrorDetails]. Use it for
// messages written for the caller, such as "query must not be empty".
type Error struct {
	err error
}

// Errorf formats an [*Error] like [fmt.Errorf]. A %w verb wraps its
// operand, so [errors.Is] and [errors.As] see through the result.
func Errorf(format string, args ...any) *Error {
	return &Error{err: fmt.Errorf(format, args...)}
}

// Error returns the formatted message.
func (e *Error) Error() string { return e.err.Error() }

// Unwrap returns the error built by [fmt.Errorf], whose own Unwrap returns
// the operands of any %w verbs.
func (e *Error) Unwrap() error { return e.err }

// ErrNotFound reports that a resource does not exist. A resource handler
// that returns an error wrapping it answers the read with the protocol's
// resource-not-found error.
var ErrNotFound = errors.New("not found")

// errMasked is what a client sees in place of a handler error that
// [WithMaskErrorDetails] hides.
var errMasked = errors.New("internal error; the server logged the details")

// visible returns the error a client may see for err. With masking off,
// that is err. With masking on, it is the [*Error] that err wraps, so a
// message added by wrapping it is hidden too, or else errMasked; the server
// logs err in that case so the details are not lost.
func (s *Server) visible(err error) error {
	if !s.cfg.maskErrors {
		return err
	}
	if shown, ok := errors.AsType[*Error](err); ok {
		return shown
	}
	s.logger().Error("handler error hidden from the client", "error", err)
	return errMasked
}
