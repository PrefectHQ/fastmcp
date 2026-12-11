package middleware

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// safeText returns the message of err that the client may see even when
// the server was built with [fastmcp.WithMaskErrorDetails], and whether
// there is one: the message of a [*fastmcp.Error] anywhere in err, of a
// *jsonrpc.Error that is err itself (a handler's own JSON-RPC error, or
// one a middleware built), and of a [*RateLimitError].
//
// A *jsonrpc.Error that only an error wraps is not safe: a tool that fails
// with an upstream server's error wraps it, and masking hides it.
func safeText(err error) (string, bool) {
	//nolint:errorlint // Only an error that is itself a *jsonrpc.Error is sent unmasked.
	if rpc, ok := err.(*jsonrpc.Error); ok {
		return rpc.Message, true
	}
	if limited, ok := errors.AsType[*RateLimitError](err); ok {
		return limited.Error(), true
	}
	if shown, ok := errors.AsType[*fastmcp.Error](err); ok {
		return shown.Error(), true
	}
	return "", false
}

// showsDetails reports whether a middleware may write the full text of
// an error where a client can read it: when the server does not mask
// errors, so the client sees the text anyway, or when the middleware was
// configured with details. A server that masks them
// ([fastmcp.WithMaskErrorDetails]) hides the text from clients, and
// middleware sees an error before the server masks it, so the middleware
// has to apply the same rule.
func showsDetails(ctx context.Context, details bool) bool {
	return details || !fastmcp.MasksErrorDetails(ctx)
}

// loggable returns the text a middleware may write about err: its full
// message when showsDetails says so or the message is safe, and otherwise
// only its type, so a log line carries nothing that masking hides from the
// client. The server logs the original of an error it masks.
func loggable(ctx context.Context, err error, details bool) string {
	if showsDetails(ctx, details) {
		return err.Error()
	}
	if text, ok := safeText(err); ok {
		return text
	}
	return "(" + errorType(err) + "; details hidden)"
}

// loggerOrDefault returns logger, or [slog.Default] when logger is nil.
func loggerOrDefault(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}

// errorType names the type of the innermost error that err wraps.
func errorType(err error) string {
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			return fmt.Sprintf("%T", err)
		}
		err = inner
	}
}
