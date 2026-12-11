package middleware

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// defaultMaxPayloadLength is how many characters of a payload
// [LoggingMiddleware] logs, as in Python FastMCP.
const defaultMaxPayloadLength = 1000

// LoggingOptions configures [LoggingMiddleware] and
// [StructuredLoggingMiddleware]. The zero value logs every message at
// info level, with no payload, to [slog.Default].
type LoggingOptions struct {
	// Logger receives the messages. The default is [slog.Default].
	Logger *slog.Logger
	// Level is the level of every message except an error, which logs at
	// [slog.LevelError]. The zero value is [slog.LevelInfo].
	Level slog.Level
	// IncludePayloads adds the request's params to the first message of
	// each request, as JSON, with the name of their Go type.
	IncludePayloads bool
	// IncludePayloadLength adds the length of the params' JSON, in
	// characters, to the first message of each request.
	IncludePayloadLength bool
	// EstimatePayloadTokens adds the length of the params' JSON divided
	// by four, a rough count of tokens, to the first message of each
	// request.
	EstimatePayloadTokens bool
	// MaxPayloadLength cuts a logged payload to this many characters and
	// adds "...". Zero means 1000 for [LoggingMiddleware] and no limit
	// for [StructuredLoggingMiddleware], as in Python FastMCP; a negative
	// value means no limit for both. The length and token estimate
	// measure the whole payload.
	MaxPayloadLength int
	// Methods lists the JSON-RPC methods to log, such as "tools/call".
	// A nil list logs every method; an empty one logs none.
	Methods []string
	// PayloadSerializer turns a request's params into the payload text,
	// in place of JSON encoding. When it returns an error, the
	// middleware logs a warning and uses JSON encoding.
	PayloadSerializer func(params any) (string, error)
	// ErrorDetails puts the full text of every error in the error
	// message even when the server masks error details
	// ([fastmcp.WithMaskErrorDetails]). Go middleware sees an error
	// before the server masks it, so when the server masks, only the
	// text a client could see is logged by default, and for any other
	// error its type. When the server does not mask, the full text is
	// logged whatever this says, because clients see it anyway.
	ErrorDetails bool
}

// LoggingMiddleware logs every request and notification as a
// space-separated list of key=value pairs: a start message, then a success
// or an error message with the duration. It is Python FastMCP's
// LoggingMiddleware.
//
// A message looks like
//
//	event=request_start method=tools/call source=client
//	event=request_success method=tools/call source=client duration_ms=1.25
//	event=request_error method=tools/call source=client duration_ms=1.25 error=...
//
// where the event is request or notification followed by _start,
// _success, or _error. The payload options add payload_tokens,
// payload_length, payload, and payload_type to the start message.
type LoggingMiddleware struct {
	fastmcp.BaseMiddleware
	log messageLogger
}

// NewLoggingMiddleware returns a [LoggingMiddleware] configured by opts.
func NewLoggingMiddleware(opts LoggingOptions) *LoggingMiddleware {
	return &LoggingMiddleware{log: newMessageLogger(opts, false)}
}

// OnMessage logs the message around the rest of the chain.
func (m *LoggingMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	return m.log.run(ctx, method, req, next)
}

// StructuredLoggingMiddleware logs what [LoggingMiddleware] logs, with each
// message as one JSON object, for log systems that parse it. It is Python
// FastMCP's StructuredLoggingMiddleware.
type StructuredLoggingMiddleware struct {
	fastmcp.BaseMiddleware
	log messageLogger
}

// NewStructuredLoggingMiddleware returns a [StructuredLoggingMiddleware]
// configured by opts.
func NewStructuredLoggingMiddleware(opts LoggingOptions) *StructuredLoggingMiddleware {
	return &StructuredLoggingMiddleware{log: newMessageLogger(opts, true)}
}

// OnMessage logs the message around the rest of the chain.
func (m *StructuredLoggingMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	return m.log.run(ctx, method, req, next)
}

// messageLogger is what the two logging middleware share.
type messageLogger struct {
	opts       LoggingOptions
	logger     *slog.Logger
	structured bool
}

func newMessageLogger(opts LoggingOptions, structured bool) messageLogger {
	if opts.MaxPayloadLength == 0 && !structured {
		opts.MaxPayloadLength = defaultMaxPayloadLength
	}
	return messageLogger{opts: opts, logger: loggerOrDefault(opts.Logger), structured: structured}
}

func (l messageLogger) run(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if l.opts.Methods != nil && !slices.Contains(l.opts.Methods, method) {
		return next(ctx, method, req)
	}
	kind := "request"
	if strings.HasPrefix(method, "notifications/") {
		kind = "notification"
	}
	l.emit(ctx, l.opts.Level, l.start(ctx, kind, method, req))

	began := time.Now()
	res, err := next(ctx, method, req)
	base := []field{{"method", method}, {"source", "client"}, {"duration_ms", durationMS(began)}}
	if err != nil {
		fields := append([]field{{"event", kind + "_error"}}, base...)
		l.emit(ctx, slog.LevelError, append(fields, field{"error", loggable(ctx, err, l.opts.ErrorDetails)}))
		return res, err
	}
	l.emit(ctx, l.opts.Level, append([]field{{"event", kind + "_success"}}, base...))
	return res, nil
}

func (l messageLogger) emit(ctx context.Context, level slog.Level, fields []field) {
	if l.structured {
		l.logger.Log(ctx, level, formatJSON(fields))
		return
	}
	l.logger.Log(ctx, level, formatText(fields))
}

// start returns the fields of the message logged before the request runs.
func (l messageLogger) start(ctx context.Context, kind, method string, req mcp.Request) []field {
	fields := []field{{"event", kind + "_start"}, {"method", method}, {"source", "client"}}
	o := l.opts
	if !o.IncludePayloads && !o.IncludePayloadLength && !o.EstimatePayloadTokens {
		return fields
	}
	params := req.GetParams()
	payload := l.serialize(ctx, method, params)
	length := utf8.RuneCountInString(payload)
	if o.EstimatePayloadTokens {
		fields = append(fields, field{"payload_tokens", length / 4})
	}
	if o.IncludePayloadLength {
		fields = append(fields, field{"payload_length", length})
	}
	if o.IncludePayloads {
		if o.MaxPayloadLength > 0 && length > o.MaxPayloadLength {
			payload = string([]rune(payload)[:o.MaxPayloadLength]) + "..."
		}
		fields = append(fields, field{"payload", payload}, field{"payload_type", paramsType(params)})
	}
	return fields
}

// serialize returns the payload text of params.
func (l messageLogger) serialize(ctx context.Context, method string, params any) string {
	if l.opts.PayloadSerializer != nil {
		text, err := l.opts.PayloadSerializer(params)
		if err == nil {
			return text
		}
		l.logger.Log(ctx, slog.LevelWarn, fmt.Sprintf("Failed to serialize payload due to %v: request %s client.", err, method))
	}
	data, err := json.Marshal(params)
	if err != nil {
		return fmt.Sprint(params)
	}
	return string(data)
}

// paramsType names the Go type of a request's params without its package
// or pointer, such as CallToolParamsRaw.
func paramsType(params mcp.Params) string {
	return reflect.TypeOf(params).Elem().Name()
}

// durationMS returns the time since began in milliseconds, rounded to two
// decimals as Python FastMCP rounds it.
func durationMS(began time.Time) float64 {
	return math.Round(float64(time.Since(began))/float64(time.Millisecond)*100) / 100
}
