package events

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// subscriptionIDKey is the _meta key whose value names the events/stream
// request a notification belongs to: the request's JSON-RPC ID.
const subscriptionIDKey = "io.modelcontextprotocol/subscriptionId"

// The heartbeat interval a stream grants: what the client asks for,
// within these bounds, as Python FastMCP grants it.
const (
	defaultHeartbeat = 30 * time.Second
	minHeartbeat     = time.Second
	maxHeartbeat     = time.Minute
)

// streamBatch is the most events one read of a stream holds. A longer
// backlog is read in turns, so a stream holds at most this many events in
// memory however far behind its cursor is, and a client too slow to take
// them fails the push timeout (see [fastmcp.WithPushTimeout]) instead of
// growing a queue.
const streamBatch = 500

// codeServerShuttingDown is the code of the error that ends a stream
// when the server shuts down. Clients treat it as a stream cut off, as
// they treat a closed connection, and open the stream again from their
// cursor, on this server once it is back or on another replica.
const codeServerShuttingDown = -32000

// terminalCodes are the codes of a read error that ends the subscription.
var terminalCodes = map[int64]bool{CodeNotFound: true, CodeForbidden: true, CodeUnsupported: true}

type streamParams struct {
	mcp.ParamsBase
	Name        string          `json:"name"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	Cursor      string          `json:"cursor,omitempty"`
	MaxAgeMs    *int64          `json:"maxAgeMs,omitempty"`
	HeartbeatMs *int64          `json:"heartbeatMs,omitempty"`
}

type streamResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

// A pushStream is one open events/stream: where its frames go, when it
// last sent one, for the heartbeat, and the error of the first push that
// failed. After a failed push the stream sends nothing more, and its
// handler returns that error the next time it checks.
type pushStream struct {
	pusher    *push.Pusher
	meta      map[string]any
	heartbeat time.Duration
	lastSent  time.Time
	err       error
}

// send pushes one notifications/events/<kind> frame. An event's own _meta
// rides along, but the subscription ID is what routes the frame, so it
// wins a clash.
func (s *pushStream) send(ctx context.Context, kind string, fields, eventMeta map[string]any) {
	if s.err != nil {
		return
	}
	meta := s.meta
	if len(eventMeta) > 0 {
		meta = make(map[string]any, len(eventMeta)+1)
		for k, v := range eventMeta {
			meta[k] = v
		}
		meta[subscriptionIDKey] = s.meta[subscriptionIDKey]
	}
	fields["_meta"] = meta
	s.err = s.pusher.Notify(ctx, "notifications/events/"+kind, fields)
	s.lastSent = time.Now()
}

func (s *pushStream) active(ctx context.Context, cursor string, truncated bool) {
	s.send(ctx, "active", map[string]any{
		"cursor":      optional(cursor),
		"truncated":   truncated,
		"heartbeatMs": s.heartbeat.Milliseconds(),
	}, nil)
}

// stream serves one events/stream subscription: it pushes the events
// after the request's cursor, then waits for an emit or the poll interval
// and reads again, sending a heartbeat whenever the granted interval
// passes with nothing else sent. It ends when the client goes away, when
// a read fails with an error that ends the subscription, which it sends
// as notifications/events/terminated, or when the server shuts down.
func (x *Extension) stream(ctx context.Context, p *streamParams) (*streamResult, error) {
	if !x.push {
		return nil, unsupported("Push delivery is not offered by this server")
	}
	pusher, ok := push.From(ctx)
	if !ok {
		return nil, unsupported("This server's transport cannot carry a stream")
	}
	if err := checkLimits(p.MaxAgeMs, nil, p.HeartbeatMs); err != nil {
		return nil, err
	}
	reg, err := x.subscription(ctx, p.Name, p.Arguments)
	if err != nil {
		return nil, err
	}
	closeStream, err := x.openStream(ctx)
	if err != nil {
		return nil, err
	}
	defer closeStream()
	heartbeat := defaultHeartbeat
	if p.HeartbeatMs != nil {
		heartbeat = min(max(millis(*p.HeartbeatMs), minHeartbeat), maxHeartbeat)
	}
	s := &pushStream{
		pusher:    pusher,
		meta:      map[string]any{subscriptionIDKey: pusher.RequestID()},
		heartbeat: heartbeat,
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopping := fastmcp.Stopping(ctx)
	go func() {
		select {
		case <-stopping:
			cancel()
		case <-ctx.Done():
		}
	}()
	err = x.serveStream(ctx, s, reg, p)
	select {
	case <-stopping:
		return nil, &jsonrpc.Error{Code: codeServerShuttingDown, Message: "The server is shutting down"}
	default:
	}
	if err != nil {
		return nil, err
	}
	return &streamResult{ResultBase: mcp.ResultBase{Meta: s.meta}, ResultType: "complete"}, nil
}

func (x *Extension) serveStream(ctx context.Context, s *pushStream, reg *registration, p *streamParams) error {
	batch, err := reg.poll(ctx, pollRequest{args: p.Arguments, cursor: p.Cursor, maxAgeMs: p.MaxAgeMs, maxEvents: streamBatch, readerCap: streamBatch})
	if err != nil {
		return x.wireError(ctx, p.Name, err)
	}
	// A backlog's cursor is the position after all of it, so a client that
	// stops partway must still hold the position it asked from.
	cursor := batch.cursor
	if len(batch.events) > 0 && p.Cursor != "" {
		cursor = p.Cursor
	}
	s.active(ctx, cursor, batch.truncated)
	for s.err == nil {
		for i, e := range batch.events {
			// Only the batch's cursor is known, so it rides the last event;
			// earlier ones keep the position before the batch.
			after := cursor
			if i == len(batch.events)-1 {
				after = batch.cursor
			}
			o := toOccurrence(p.Name, e)
			s.send(ctx, "event", map[string]any{"eventId": o.EventID, "name": o.Name, "timestamp": o.Timestamp, "data": o.Data, "cursor": optional(after)}, o.Meta)
		}
		cursor = batch.cursor
		if !batch.hasMore {
			if err = x.idle(ctx, s, reg, cursor, x.nextPoll(batch)); err != nil {
				return err
			}
		}
		batch, err = reg.poll(ctx, pollRequest{args: p.Arguments, cursor: cursor, maxEvents: streamBatch, readerCap: streamBatch})
		if err != nil {
			rpcErr := x.frameError(ctx, p.Name, err)
			if terminalCodes[rpcErr.Code] {
				s.send(ctx, "terminated", map[string]any{"error": rpcErr}, nil)
				return s.err
			}
			s.send(ctx, "error", map[string]any{"error": rpcErr}, nil)
			batch = rawBatch{cursor: cursor}
		}
		if batch.truncated {
			// As on the first batch: a gap whose events are still to come
			// keeps the position before them, so a client that persists
			// this cursor and stops never skips the batch.
			at := batch.cursor
			if len(batch.events) > 0 {
				at = cursor
			}
			s.active(ctx, at, true)
		}
	}
	return s.err
}

// idle waits up to interval for an event after cursor, sending a
// heartbeat whenever the stream's heartbeat interval passes with nothing
// sent. It returns ctx's error when ctx ends, the push's when a heartbeat
// fails, and the log's when waiting fails.
func (x *Extension) idle(ctx context.Context, s *pushStream, reg *registration, cursor string, interval time.Duration) error {
	deadline := time.Now().Add(interval)
	for {
		remaining := time.Until(deadline)
		if s.err != nil {
			return s.err
		}
		if remaining <= 0 {
			return nil
		}
		untilHeartbeat := time.Until(s.lastSent.Add(s.heartbeat))
		if untilHeartbeat <= 0 {
			s.send(ctx, "heartbeat", map[string]any{"cursor": optional(cursor)}, nil)
			continue
		}
		waitCtx, cancel := context.WithTimeout(ctx, min(remaining, untilHeartbeat))
		err := reg.wait(waitCtx, cursor)
		cancel()
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil:
			return nil
		case !errors.Is(err, context.DeadlineExceeded):
			return x.wireError(ctx, reg.name, err)
		}
	}
}

// unsupported is the -32026 error for push delivery the server cannot
// offer.
func unsupported(msg string) error {
	return &jsonrpc.Error{Code: CodeUnsupported, Message: msg, Data: mustJSON(map[string]any{"feature": "deliveryMode", "value": "push"})}
}
