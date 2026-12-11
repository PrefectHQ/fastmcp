package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A UserIDMode says how [UsageMiddleware] reports the authenticated user.
type UserIDMode string

const (
	// UserIDHashed reports a keyed SHA-256 digest of the user, so usage
	// can be grouped by user without exporting the identity. It needs
	// [UsageOptions.UserIDSalt]. It is the default.
	UserIDHashed UserIDMode = "hashed"
	// UserIDRaw reports the token's subject, or its client ID.
	UserIDRaw UserIDMode = "raw"
	// UserIDOmit reports no user.
	UserIDOmit UserIDMode = "omit"
)

// A Usage describes one tool call or prompt get, for a [UsageRecorder].
// Its fields are the facts Python FastMCP puts on the
// mcp.server.operation.duration metric, with the names of the
// OpenTelemetry MCP semantic conventions beside them.
type Usage struct {
	// Method is "tools/call" or "prompts/get" (mcp.method.name).
	Method string
	// Name is the tool or prompt the client asked for (gen_ai.tool.name
	// or gen_ai.prompt.name). It is empty when the server has no such
	// component, because the name is then whatever the client sent.
	Name string
	// Duration runs from when the request reaches the middleware until
	// the result returns to it.
	Duration time.Duration
	// ErrorType is empty for a call that succeeded (error.type). It is
	// "tool_error" for a tool result with isError set or a tool that
	// failed, "cancelled" for a request whose context ended, the JSON-RPC
	// code as text for a protocol error, except the codes the conventions
	// treat as the client's mistake (-32700, -32600, -32601, -32602,
	// -32002).
	ErrorType string
	// StatusCode is the JSON-RPC error code as text, when the request
	// failed with a protocol error (rpc.status_code). It is set for the
	// client's-mistake codes that ErrorType leaves empty.
	StatusCode string
	// User identifies the authenticated user, or is empty when there is
	// none or the mode is [UserIDOmit]. With [UserIDHashed] it is the
	// first 32 characters of the digest, and UserHashed is true
	// (enduser.pseudo.id); otherwise it is the identity itself
	// (enduser.id).
	User       string
	UserHashed bool
}

// A UsageRecorder receives a [Usage] for every tool call and prompt get.
// It is called on the request's goroutine, after the result is known, so
// it should not block.
type UsageRecorder interface {
	RecordUsage(ctx context.Context, usage Usage)
}

// UsageRecorderFunc is a function that is a [UsageRecorder].
type UsageRecorderFunc func(ctx context.Context, usage Usage)

// RecordUsage calls f.
func (f UsageRecorderFunc) RecordUsage(ctx context.Context, usage Usage) { f(ctx, usage) }

// UsageOptions configures [UsageMiddleware].
type UsageOptions struct {
	// Recorder receives each [Usage]. It is required.
	Recorder UsageRecorder
	// UserID says how to report the user. The default is [UserIDHashed].
	UserID UserIDMode
	// UserIDSalt is the secret key of the hashed digest. It is required
	// with [UserIDHashed], because an unkeyed digest of a known identity,
	// such as an email address, can be recomputed and matched.
	UserIDSalt []byte
}

// UsageMiddleware reports each tool call and prompt get to a
// [UsageRecorder], once, with how long it took, whether it failed, and who
// called. It is Python FastMCP's UsageMiddleware; Python records the same
// facts on an OpenTelemetry histogram, and a recorder can do that here.
//
// The duration is as the middleware sees it, so add it before the middleware
// that handle errors or answer without calling the rest of the chain.
// A failure is classified by what the client will receive, with one
// limit: a tool's failure and any other error that wraps a *jsonrpc.Error
// are told apart by that wrapping alone. A call that starts a background
// task is measured at submission.
type UsageMiddleware struct {
	fastmcp.BaseMiddleware
	opts UsageOptions
}

// NewUsageMiddleware returns a [UsageMiddleware] configured by opts. It
// panics when Recorder is nil, when UserID is not one of the modes, or
// when it is hashed and UserIDSalt is empty.
func NewUsageMiddleware(opts UsageOptions) *UsageMiddleware {
	if opts.Recorder == nil {
		panic("middleware: NewUsageMiddleware: Recorder is nil")
	}
	if opts.UserID == "" {
		opts.UserID = UserIDHashed
	}
	switch opts.UserID {
	case UserIDHashed:
		if len(opts.UserIDSalt) == 0 {
			panic("middleware: NewUsageMiddleware: hashing user IDs needs a secret key; set UserIDSalt, or choose UserIDRaw to record identities as they are, or UserIDOmit to record no user")
		}
	case UserIDRaw, UserIDOmit:
	default:
		panic(fmt.Sprintf("middleware: NewUsageMiddleware: UserID must be UserIDHashed, UserIDRaw, or UserIDOmit, not %q", opts.UserID))
	}
	return &UsageMiddleware{opts: opts}
}

// OnCallTool reports the tool call.
func (m *UsageMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	began := time.Now()
	res, err := next(ctx, req)
	u := Usage{Method: "tools/call", Name: req.Params.Name}
	if result, ok := res.(*mcp.CallToolResult); ok && err == nil && result.IsError {
		u.ErrorType = "tool_error"
	}
	if err != nil {
		_, known := fastmcp.LookupTool(ctx, req.Params.Name)
		m.record(ctx, u, began, err, known)
		return res, err
	}
	m.record(ctx, u, began, nil, true)
	return res, nil
}

// OnGetPrompt reports the prompt get.
func (m *UsageMiddleware) OnGetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	began := time.Now()
	res, err := next(ctx, req)
	u := Usage{Method: "prompts/get", Name: req.Params.Name}
	if err != nil {
		_, known := fastmcp.LookupPrompt(ctx, req.Params.Name)
		m.record(ctx, u, began, err, known)
		return res, err
	}
	m.record(ctx, u, began, nil, true)
	return res, nil
}

// record completes u from err and the identity in ctx and hands it to the
// recorder. known says whether the server has a component of the name.
func (m *UsageMiddleware) record(ctx context.Context, u Usage, began time.Time, err error, known bool) {
	u.Duration = time.Since(began)
	if err != nil {
		u.ErrorType, u.StatusCode = classifyUsage(ctx, u.Method, err)
		if !known {
			u.Name = ""
		}
	}
	u.User, u.UserHashed = m.user(ctx)
	m.opts.Recorder.RecordUsage(ctx, u)
}

// user returns the identity to report for the request in ctx.
func (m *UsageMiddleware) user(ctx context.Context) (string, bool) {
	if m.opts.UserID == UserIDOmit {
		return "", false
	}
	token, ok := fastmcp.AccessToken(ctx)
	if !ok {
		return "", false
	}
	identity := token.Subject
	if identity == "" {
		identity = token.ClientID
	}
	if identity == "" {
		return "", false
	}
	if m.opts.UserID == UserIDRaw {
		return identity, false
	}
	mac := hmac.New(sha256.New, m.opts.UserIDSalt)
	mac.Write([]byte(identity))
	return hex.EncodeToString(mac.Sum(nil))[:32], true
}

// clientErrorCodes are the codes the OpenTelemetry conventions say describe
// a request the server could not serve, not a failure of the server.
var clientErrorCodes = map[int64]bool{-32700: true, -32600: true, -32601: true, -32602: true, -32002: true}

// classifyUsage returns the error type and status code for a request that
// failed with err, as the client will see it: a protocol error carries its
// code, a failed tool is a tool error, and any other failure is the
// internal error the server sends.
func classifyUsage(ctx context.Context, method string, err error) (errorType, statusCode string) {
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return "cancelled", ""
	}
	code := int64(jsonrpc.CodeInternalError)
	if rpc, ok := errors.AsType[*jsonrpc.Error](err); ok {
		code = rpc.Code
	} else if method == "tools/call" {
		return "tool_error", ""
	}
	statusCode = strconv.FormatInt(code, 10)
	if clientErrorCodes[code] {
		return "", statusCode
	}
	return statusCode, statusCode
}
