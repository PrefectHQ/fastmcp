// Package middleware holds the middleware that Python FastMCP ships:
// logging, timing, error handling, retries, rate limiting, response size
// limits, tool injection, per-tool timeouts, and usage metrics. Each is a
// [fastmcp.Middleware]; add one with [fastmcp.WithMiddleware] or
// [fastmcp.Server.AddMiddleware].
//
// Go middleware sees the text of an error before the server masks it,
// where Python masks first. A middleware here that writes an error's
// message to a log, or sends it to the client in another error, asks
// [fastmcp.MasksErrorDetails] whether the server masks. When it does not,
// the full text is written, because clients see it anyway. When it does,
// only the text the client could see is written, unless the middleware was
// configured with ErrorDetails. See [LoggingOptions.ErrorDetails].
package middleware
