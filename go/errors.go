package fastmcp

import (
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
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

// A failure is a component handler's error or panic, with the call it
// failed. Middleware sees it and, through Unwrap, its cause; the dispatcher
// decides what the client sees, after the middleware, with visible.
type failure struct {
	call binding
	err  error
}

func (f *failure) Error() string { return f.err.Error() }

func (f *failure) Unwrap() error { return f.err }

// visible returns the error a client may see for err, which wraps f when a
// handler failed and is nil when it did not. With masking off, that is err.
// With masking on, it is the [*Error] that err wraps, so a message added by
// wrapping it is hidden too, or else a message that names only the call,
// or "Internal server error" when there is no call to name; the server
// logs err in those cases, when logHidden is true, so the details are not
// lost.
func (s *Server) visible(f *failure, err error, logHidden bool) error {
	if !s.cfg.maskErrors {
		return err
	}
	if shown, ok := errors.AsType[*Error](err); ok {
		return shown
	}
	if f == nil {
		if logHidden {
			s.logger().Error("fastmcp: an error hidden from the client", "error", err)
		}
		return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Internal server error"}
	}
	if logHidden {
		s.logger().Error("handler error hidden from the client",
			"method", f.call.Method, "name", f.call.Name, "error", err)
	}
	return maskedError(f.call)
}

// maskedError returns the message Python FastMCP sends in place of a hidden
// error, which names the call and nothing else.
func maskedError(b binding) error {
	switch b.Method {
	case "resources/read":
		return fmt.Errorf("Error reading resource '%s'", b.Name)
	case "prompts/get":
		return fmt.Errorf("Error rendering prompt '%s'", b.Name)
	}
	return fmt.Errorf("Error calling tool '%s'", b.Name)
}
