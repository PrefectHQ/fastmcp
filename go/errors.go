package fastmcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/prefectlabs/fastmcp-go/internal/must"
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
// handler failed and is nil when it did not. With masking off, plain tool
// errors include the tool name. Timeouts already identify the tool.
// With masking on, it is the [*Error] that err wraps, so a message added by
// wrapping it is hidden too, or else a message that names only the call,
// or "Internal server error" when there is no call to name; the server
// logs err in those cases, when logHidden is true, so the details are not
// lost.
func (s *Server) visible(f *failure, err error, logHidden bool) error {
	if !s.cfg.maskErrors {
		if _, shown := errors.AsType[*Error](err); !shown && f != nil && f.call.Method == "tools/call" && !errors.Is(err, ErrToolTimeout) {
			return fmt.Errorf("%s: %w", maskedError(f.call).Error(), err)
		}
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
		return fmt.Errorf("Error reading resource %s", errorName(b.Name))
	case "prompts/get":
		return fmt.Errorf("Error rendering prompt %s", errorName(b.Name))
	}
	return fmt.Errorf("Error calling tool %s", errorName(b.Name))
}

func missingResource(uri string) error {
	return &jsonrpc.Error{
		Code:    jsonrpc.CodeInvalidParams,
		Message: "Resource not found: " + errorName(uri),
		Data:    must.Value(json.Marshal(map[string]string{"uri": uri})),
	}
}

// Python FastMCP uses repr for the name in a client-visible error.
func errorName(name string) string {
	quote := '\''
	if strings.ContainsRune(name, '\'') && !strings.ContainsRune(name, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range name {
		switch {
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r == '\n':
			b.WriteString("\\n")
		case r == '\t':
			b.WriteString("\\t")
		case r == '\r':
			b.WriteString("\\r")
		case r <= 0xff:
			fmt.Fprintf(&b, "\\x%02x", r)
		case r <= 0xffff:
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			fmt.Fprintf(&b, "\\U%08x", r)
		}
	}
	b.WriteRune(quote)
	return b.String()
}
