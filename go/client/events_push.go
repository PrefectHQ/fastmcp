package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A push subscription's stream follows Python FastMCP's: the server has
// activationTimeout to send the first frame, and three heartbeats after
// that; a stream that goes quiet or is cut off is opened again from the
// cursor up to maxReconnects times in a row, after a backoff of
// reconnectBaseDelay doubled each time, with jitter. A stream that
// delivered new events, or lived healthyStream, resets the count.
const (
	activationTimeout  = 90 * time.Second
	maxReconnects      = 4
	reconnectBaseDelay = time.Second
	healthyStream      = 10 * time.Second
	rememberedEventIDs = 1024
	// maxHeartbeatMs is the longest heartbeat whose quiet limit, three
	// heartbeats, a Duration holds: about 97 years.
	maxHeartbeatMs = math.MaxInt64 / 3 / int64(time.Millisecond)
)

// errQuiet is the cause that ends a stream that went quiet.
var errQuiet = errors.New("the event stream went quiet")

// How a stream ended: for good, in a way worth opening it again, or with
// headers the server refused.
type streamEnd int

const (
	streamOver streamEnd = iota
	streamCut
	streamRefusedHeaders
)

// push holds the subscription's streams open, one after another, until
// the subscription ends, and returns the error it ends with.
func (s *EventSubscription) push() error {
	reconnects, relisted := 0, false
	for {
		end, healthy, err := s.open()
		s.mu.Lock()
		if s.active {
			relisted = false
		}
		s.mu.Unlock()
		switch end {
		case streamOver:
			return err
		case streamRefusedHeaders:
			if relisted {
				return err
			}
			relisted = true
			if relistErr := s.relist(err); relistErr != nil {
				return relistErr
			}
			continue
		case streamCut:
			// Opened again below, after a backoff.
		}
		if healthy {
			reconnects = 0
		}
		if reconnects >= maxReconnects {
			return err
		}
		delay := time.Duration(float64(reconnectBaseDelay<<reconnects) * (0.5 + rand.Float64()/2)) //nolint:gosec // G404: jitter needs no secure randomness
		reconnects++
		s.c.logger.Warn("event stream ended; reconnecting", "event", s.name, "reason", err, "delay", delay, "attempt", reconnects, "of", maxReconnects)
		if err := sleep(s.ctx, delay); err != nil {
			// finish drops the error of the subscription's context.
			return err
		}
	}
}

// open holds one events/stream request open until it ends, and returns
// how it ended, whether it was healthy, and its error.
func (s *EventSubscription) open() (end streamEnd, healthy bool, err error) {
	ctx, cancel := context.WithCancelCause(s.ctx)
	defer cancel(nil)
	s.mu.Lock()
	s.stream++
	stream := s.stream
	now := time.Now()
	s.openedFrom, s.openedAt, s.lastFrame, s.progressed, s.active = s.cursor, now, now, false, false
	s.quietLimit = activationTimeout
	s.quiet = time.AfterFunc(activationTimeout, func() { cancel(errQuiet) })
	params := &streamParams{Name: s.name, Arguments: s.args, Cursor: s.cursor}
	s.mu.Unlock()

	call := &rawCall{
		header:         s.c.eventHeaders(s.name, s.args),
		onNotification: func(method string, params json.RawMessage) { s.receive(stream, method, params) },
	}
	_, err = mcp.CallCustomMethod[*streamParams, *emptyResult](withRawCall(ctx, call), s.c.session, "events/stream", params)

	s.mu.Lock()
	s.quiet.Stop()
	ended := s.ended
	healthy = s.progressed || s.lastFrame.Sub(s.openedAt) >= healthyStream
	s.mu.Unlock()
	var refusal *jsonrpc.Error
	isRefusal := errors.As(err, &refusal)
	switch {
	case ended || s.ctx.Err() != nil:
		// A termination, an overflow, Close, or the caller's ctx.
		return streamOver, false, nil
	case errors.Is(context.Cause(ctx), errQuiet):
		return streamCut, healthy, fmt.Errorf("client: the event stream for %q went quiet: %w", s.name, errQuiet)
	case isRefusal && refusal.Code == codeHeaderMismatch:
		return streamRefusedHeaders, healthy, err
	case isRefusal && refusal.Code == codeConnectionClosed, cutOff(err):
		return streamCut, healthy, err
	}
	// The server ended the stream or refused it, or the transport failed.
	return streamOver, false, err
}

// cutOff reports whether err is go-sdk's error for a call whose HTTP
// response ended before the result, the stream that Python FastMCP's SDK
// reports as closed. go-sdk has no sentinel for it.
func cutOff(err error) bool {
	return err != nil && strings.Contains(err.Error(), "request terminated without response")
}

// receive handles one notifications/events/* message of the stream with
// the given number, in the order the server sent them. The client's tap
// calls it from the connection's reader, so it must not block.
func (s *EventSubscription) receive(stream int, method string, params json.RawMessage) {
	kind := strings.TrimPrefix(method, eventsNotificationPrefix)
	var f frame
	if json.Unmarshal(params, &f) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || stream != s.stream {
		return
	}
	s.lastFrame = time.Now()
	switch kind {
	case "active":
		s.advance(f)
		s.active = true
		s.noteGap(f.Truncated)
		if f.HeartbeatMs > 0 {
			// A heartbeat too long for a Duration would overflow to a
			// negative limit, and every stream would count as quiet.
			s.quietLimit = 3 * time.Duration(min(f.HeartbeatMs, maxHeartbeatMs)) * time.Millisecond
		}
		s.confirm()
	case "heartbeat":
		s.advance(f)
	case "event":
		s.deliver(f, params)
	case "error":
		s.c.logger.Warn("event reported an error", "event", s.name, "error", f.Error)
	case "terminated":
		err := f.Error
		if err == nil {
			err = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "subscription terminated"}
		}
		s.stop(err)
		return
	}
	s.quiet.Reset(s.quietLimit)
}

// deliver passes on the event in an event frame, unless the subscription
// delivered it before. s.mu is held.
func (s *EventSubscription) deliver(f frame, params json.RawMessage) {
	var event Event
	if json.Unmarshal(params, &event) != nil {
		return
	}
	if event.ID != "" && s.seen[event.ID] {
		s.advance(f)
		return
	}
	// The routing ID is the stream's, not the event's.
	delete(event.Meta, subscriptionIDMetaKey)
	if len(event.Meta) == 0 {
		event.Meta = nil
	}
	select {
	case s.events <- &event:
		s.advance(f)
	default:
		// The cursor stays before the event the reader lost.
		s.stop(ErrEventBacklogFull)
		return
	}
	if event.Cursor != s.openedFrom {
		s.progressed = true
	}
	s.remember(event.ID)
}

// advance moves the cursor to the one f carries, if any.
func (s *EventSubscription) advance(f frame) {
	if f.Cursor != nil {
		s.cursor = *f.Cursor
	}
}

// stop ends the subscription with err and cancels its stream. s.mu is
// held.
func (s *EventSubscription) stop(err error) {
	s.err = err
	s.ended = true
	close(s.events)
	s.cancel()
}
