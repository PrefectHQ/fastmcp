package events

import (
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type listParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type listResult struct {
	mcp.ResultBase
	Events     []eventType `json:"events"`
	ResultType string      `json:"resultType"`
}

// list answers events/list with every event type, sorted by name, in one
// page.
func (x *Extension) list(context.Context, *listParams) (*listResult, error) {
	regs := x.registrations()
	types := make([]eventType, 0, len(regs))
	for _, r := range regs {
		types = append(types, r.descriptor(x.push, x.webhooks != nil))
	}
	return &listResult{Events: types, ResultType: "complete"}, nil
}

type pollParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Cursor    string          `json:"cursor,omitempty"`
	MaxAgeMs  *int64          `json:"maxAgeMs,omitempty"`
	MaxEvents *int            `json:"maxEvents,omitempty"`
}

// occurrence is one event as the wire carries it.
type occurrence struct {
	EventID   string          `json:"eventId"`
	Name      string          `json:"name"`
	Timestamp string          `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
	Meta      map[string]any  `json:"_meta,omitempty"`
}

type pollResult struct {
	mcp.ResultBase
	Events     []occurrence `json:"events"`
	Cursor     *string      `json:"cursor,omitempty"`
	Truncated  bool         `json:"truncated"`
	HasMore    bool         `json:"hasMore"`
	NextPollMs int64        `json:"nextPollMs"`
	ResultType string       `json:"resultType"`
}

// subscription returns the event type a poll, stream, or webhook request
// names, after checking the request's headers and that the type exists.
func (x *Extension) subscription(ctx context.Context, name string, args json.RawMessage) (*registration, error) {
	reg := x.registration(name)
	var input any
	if reg != nil {
		input = reg.inputSchema()
	}
	if err := fastmcp.CheckRequestHeaders(ctx, name, input, args); err != nil {
		return nil, err
	}
	if reg == nil {
		return nil, notFound(name)
	}
	return reg, nil
}

// poll answers events/poll with the events after the request's cursor.
func (x *Extension) poll(ctx context.Context, p *pollParams) (*pollResult, error) {
	if err := checkLimits(p.MaxAgeMs, p.MaxEvents, nil); err != nil {
		return nil, err
	}
	reg, err := x.subscription(ctx, p.Name, p.Arguments)
	if err != nil {
		return nil, err
	}
	req := pollRequest{args: p.Arguments, cursor: p.Cursor, maxAgeMs: p.MaxAgeMs}
	if p.MaxEvents != nil {
		req.maxEvents, req.readerCap = *p.MaxEvents, *p.MaxEvents
	}
	batch, err := reg.poll(ctx, req)
	if err != nil {
		return nil, x.wireError(ctx, p.Name, err)
	}
	events := make([]occurrence, 0, len(batch.events))
	for _, e := range batch.events {
		events = append(events, toOccurrence(p.Name, e))
	}
	return &pollResult{
		Events:     events,
		Cursor:     optional(batch.cursor),
		Truncated:  batch.truncated,
		HasMore:    batch.hasMore,
		NextPollMs: x.nextPoll(batch).Milliseconds(),
		ResultType: "complete",
	}, nil
}

// nextPoll returns how long to wait after batch before reading again.
func (x *Extension) nextPoll(batch rawBatch) time.Duration {
	if batch.nextPoll > 0 {
		return batch.nextPoll
	}
	return x.pollInterval
}

// checkLimits refuses the negative or zero limits Python's models refuse:
// maxAgeMs below 0, maxEvents and heartbeatMs below 1.
func checkLimits(maxAgeMs *int64, maxEvents *int, heartbeatMs *int64) error {
	switch {
	case maxAgeMs != nil && *maxAgeMs < 0:
		return invalidArguments("maxAgeMs must not be negative")
	case maxEvents != nil && *maxEvents < 1:
		return invalidArguments("maxEvents must be at least 1")
	case heartbeatMs != nil && *heartbeatMs < 1:
		return invalidArguments("heartbeatMs must be at least 1")
	}
	return nil
}

// toOccurrence returns rec as the wire carries it for the event type
// name. An event without an ID or a timestamp gets a fresh one, as
// Python FastMCP gives it.
func toOccurrence(name string, rec Record) occurrence {
	id := rec.ID
	if id == "" {
		id = newEventID()
	}
	at := rec.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	return occurrence{EventID: id, Name: name, Timestamp: at.UTC().Format(time.RFC3339Nano), Data: rec.Data, Meta: rec.Meta}
}

// optional returns nil for an empty cursor, which the wire sends as null.
func optional(cursor string) *string {
	if cursor == "" {
		return nil
	}
	return &cursor
}

// wireError returns err as the client sees it in a response: a
// *jsonrpc.Error as it is, and any other error as an internal error, which
// is logged here with its detail. Readers, logs, and stores fail with
// upstream details, such as a connection string, so the client never
// sees them, whatever WithMaskErrorDetails says, as in Python FastMCP.
func (x *Extension) wireError(ctx context.Context, name string, err error) *jsonrpc.Error {
	return x.maskedError(ctx, name, err, "Internal server error")
}

// frameError is wireError for a notifications/events/error or terminated
// frame, whose masked message is Python FastMCP's for a frame.
func (x *Extension) frameError(ctx context.Context, name string, err error) *jsonrpc.Error {
	return x.maskedError(ctx, name, err, "Internal error")
}

func (x *Extension) maskedError(ctx context.Context, name string, err error, masked string) *jsonrpc.Error {
	if rpcErr, ok := err.(*jsonrpc.Error); ok { //nolint:errorlint // only an unwrapped *jsonrpc.Error reaches the client as is, as CustomMethod sends it
		return rpcErr
	}
	x.logger.ErrorContext(ctx, "events: a request failed", "event", name, "error", err)
	return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: masked}
}

// mustJSON encodes v, which always encodes.
func mustJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}
