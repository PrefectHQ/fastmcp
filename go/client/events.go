package client

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// eventsExtensionID is the identifier of the events extension, whose
// servers deliver events to subscribers.
const eventsExtensionID = "io.modelcontextprotocol/events"

// ErrEventBacklogFull is the error of a subscription that ended because
// its reader fell 1024 events behind, as Python FastMCP's
// EventBacklogFullError is. Subscribe again from the cursor of the last
// event handled to get the events it lost.
var ErrEventBacklogFull = errors.New("the event subscription's reader fell too far behind")

// ErrEventsNotNegotiated is wrapped by the error of
// [Client.SubscribeEvents] when the client did not declare the events
// extension with [WithEventsExtension], or the server does not advertise
// it.
var ErrEventsNotNegotiated = errors.New("the events extension was not negotiated")

// WithEventsExtension declares the events extension, as passing Python
// FastMCP's EventsClientExtension does, so the client can subscribe to a
// server's events with [Client.SubscribeEvents]. The client declares it
// only over a transport that it can read raw messages from (see
// [ErrRawUnsupported]).
func WithEventsExtension() Option {
	return func(s *settings) { s.events = true }
}

// eventBacklog is how many events a subscription holds for its reader.
// The client reads every message of a connection in one place, so a
// subscription that waited for a slow reader would hold up the others.
const eventBacklog = 1024

// An Event is one occurrence of an event that a server delivered.
type Event struct {
	// ID is the server's identifier for the occurrence. An event the server
	// sends twice has the same ID both times.
	ID string `json:"eventId"`
	// Name is the event type's name.
	Name string `json:"name"`
	// Timestamp is when the event happened, in ISO 8601.
	Timestamp string `json:"timestamp"`
	// Data is the event's payload, a JSON object.
	Data json.RawMessage `json:"data"`
	// Meta is the event's own _meta, or nil.
	Meta map[string]any `json:"_meta,omitempty"`
	// Cursor is the position to resume from once this event is handled.
	// The server moves it only at the last event of a batch, so a
	// subscription that resumes from an earlier event's cursor gets the
	// rest of the batch again, with the same IDs.
	Cursor string `json:"cursor,omitempty"`
}

// streamParams are the params of events/stream.
type streamParams struct {
	mcp.ParamsBase
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
	Cursor    string         `json:"cursor,omitempty"`
}

// frame is the params of a notifications/events/* message.
type frame struct {
	Cursor      *string        `json:"cursor"`
	Truncated   bool           `json:"truncated"`
	HeartbeatMs int64          `json:"heartbeatMs"`
	Error       *jsonrpc.Error `json:"error"`
}

// addEventMethods registers the events extension's requests with the SDK.
func addEventMethods(sdk *mcp.Client) {
	// The names are not standard methods, which is all that can fail.
	_ = mcp.AddSendingCustomMethod[*streamParams, *emptyResult](sdk, "events/stream")
	_ = mcp.AddSendingCustomMethod[*pollEventsParams, *pollEventsResult](sdk, "events/poll")
	_ = mcp.AddSendingCustomMethod[*listEventsParams, *listEventsResult](sdk, "events/list")
}

// An EventSubscription is a subscription to one event type, as Python
// FastMCP's is: an events/stream request the client holds open when the
// type offers push delivery, or events/poll requests otherwise. Read its
// events from [EventSubscription.Events].
type EventSubscription struct {
	c      *Client
	name   string
	args   map[string]any
	events chan *Event
	// ctx is the subscription's; cancel ends it.
	ctx    context.Context
	cancel context.CancelFunc
	// settled is closed when the server confirms the subscription, or when
	// it ends first; confirmed says which.
	settled chan struct{}
	// done is closed when the subscription has ended.
	done chan struct{}

	mu        sync.Mutex
	confirmed bool
	cursor    string
	truncated bool
	err       error
	ended     bool
	// seen holds the IDs of the last events delivered, oldest first in
	// order, to drop the events a reopened stream sends again.
	seen  map[string]bool
	order []string
	// The stream now open: its number, which frames of an earlier stream
	// do not match, whether it is active, and its quiet timer, limit, and
	// progress.
	stream     int
	active     bool
	quiet      *time.Timer
	quietLimit time.Duration
	openedFrom string
	openedAt   time.Time
	lastFrame  time.Time
	progressed bool
}

// errEndedUnconfirmed is the error of a subscription that the server ended
// without an error before it confirmed it.
var errEndedUnconfirmed = errors.New("client: the server ended the event subscription before confirming it")

// SubscribeEvents subscribes to the event type name, with args as the
// subscription's arguments, from cursor, or from now when cursor is "",
// as Python FastMCP's subscribe_events does. It returns once the server
// confirms the subscription, or with the server's error when it refuses.
//
// It lists the server's event types first. When the type offers push
// delivery, the client holds an events/stream request open; a stream that
// the server does not start within 90 seconds, that sends nothing for
// three heartbeats, or that is cut off is opened again from the cursor,
// up to four times in a row with a backoff of about 1, 2, 4, and 8
// seconds. So against a server that never starts the stream,
// SubscribeEvents waits about 7.75 minutes, five waits of 90 seconds and
// the backoffs between them, before it returns the error, as Python
// FastMCP's subscription waits on its first event. When the type offers only polls, or the server refuses the
// stream as Unsupported, the client sends events/poll instead, as often
// as the server asks and at most once a second, and drains a backlog
// without waiting. Either way it drops events it delivered before, by ID.
// When the server answers that a request's headers do not match, the
// client lists the event types again and retries, once.
//
// The subscription lasts until ctx ends, [EventSubscription.Close] or
// [Client.Close] is called, or the server ends it. A termination, a push reader too slow
// for the backlog, an error from the server, or a transport error ends
// the subscription, and [EventSubscription.Err] says why. Over HTTP, each
// request carries the event name in Mcp-Name and the arguments the event
// type marks with x-mcp-header in Mcp-Param headers.
//
// It needs [WithEventsExtension] and a server that advertises the events
// extension, and returns an error that wraps [ErrEventsNotNegotiated]
// otherwise. It needs a transport that the client can read raw messages
// from, and returns an error that wraps [ErrRawUnsupported] over any
// other.
func (c *Client) SubscribeEvents(ctx context.Context, name string, args map[string]any, cursor string) (*EventSubscription, error) {
	if !c.tapped {
		return nil, fmt.Errorf("client: SubscribeEvents: %w", ErrRawUnsupported)
	}
	if err := c.requireEvents("SubscribeEvents"); err != nil {
		return nil, err
	}
	subCtx, cancel := c.bind(ctx)
	sub := &EventSubscription{
		c:       c,
		name:    name,
		args:    args,
		events:  make(chan *Event, eventBacklog),
		ctx:     subCtx,
		cancel:  cancel,
		settled: make(chan struct{}),
		done:    make(chan struct{}),
		cursor:  cursor,
		seen:    map[string]bool{},
	}
	if !c.start(sub.run) {
		cancel()
		return nil, fmt.Errorf("client: SubscribeEvents: %w", errClosed)
	}
	<-sub.settled
	sub.mu.Lock()
	defer sub.mu.Unlock()
	if sub.confirmed {
		return sub, nil
	}
	return nil, cmp.Or(sub.err, ctx.Err(), errEndedUnconfirmed)
}

// Events returns the channel of the subscription's events, which is
// closed when the subscription ends.
func (s *EventSubscription) Events() <-chan *Event { return s.events }

// Done returns a channel that is closed when the subscription ends.
func (s *EventSubscription) Done() <-chan struct{} { return s.done }

// Cursor returns the position after everything the server has sent on the
// subscription, events and heartbeats alike. Once the subscription has
// ended and [EventSubscription.Events] is drained, subscribe again from
// it to pick up where this one stopped. While events wait in the channel,
// resume from the Cursor of the last [Event] handled instead.
func (s *EventSubscription) Cursor() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

// Truncated reports whether the server said it skipped events that the
// cursor asked for, which leaves a gap in what the subscription delivered.
func (s *EventSubscription) Truncated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.truncated
}

// Err returns why the subscription ended: nil before it ends, and nil when
// it was closed or the server ended it without an error. A subscription
// that ended because its reader fell behind returns
// [ErrEventBacklogFull].
func (s *EventSubscription) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close ends the subscription and waits until it has ended.
func (s *EventSubscription) Close() {
	s.cancel()
	<-s.done
}

// run delivers the subscription's events, by push or by polls, until it
// ends.
func (s *EventSubscription) run() {
	push, err := s.c.offersPush(s.ctx, s.name)
	if err != nil {
		s.finish(err)
		return
	}
	if push {
		err = s.push()
		var refusal *jsonrpc.Error
		// A type can list push on a server whose transport cannot carry
		// it, so a stream refused as Unsupported falls back to polls.
		if !errors.As(err, &refusal) || refusal.Code != codeUnsupported {
			s.finish(err)
			return
		}
	}
	s.finish(s.poll())
}

// The error codes of the events extension that the client acts on.
const (
	codeConnectionClosed = -32000
	codeHeaderMismatch   = -32020
	codeUnsupported      = -32026
)

// remember records that the event with id was delivered. s.mu is held.
func (s *EventSubscription) remember(id string) {
	if id == "" {
		return
	}
	s.seen[id] = true
	s.order = append(s.order, id)
	if len(s.order) > rememberedEventIDs {
		delete(s.seen, s.order[0])
		s.order = s.order[1:]
	}
}

// relist lists the event types again after the server said a request's
// headers do not match, as Python FastMCP does.
func (s *EventSubscription) relist(refusal error) error {
	s.c.logger.Warn("the server rejected the headers of an event request; listing event types again", "event", s.name, "error", refusal)
	_, err := s.c.ListEvents(s.ctx)
	return err
}

// confirm marks the subscription confirmed. s.mu is held.
func (s *EventSubscription) confirm() {
	if !s.confirmed {
		s.confirmed = true
		close(s.settled)
	}
}

// noteGap records that the server skipped events. s.mu is held.
func (s *EventSubscription) noteGap(truncated bool) {
	if truncated {
		s.truncated = true
		s.c.logger.Warn("the server skipped events; the subscription has a gap", "event", s.name)
	}
}

// finish ends the subscription with err, unless it has ended already. An
// error from the subscription's context ending is the caller's doing,
// unless the client was closed.
func (s *EventSubscription) finish(err error) {
	if s.ctx.Err() != nil {
		err = nil
		if closedBy(s.ctx) {
			err = errClosed
		}
	}
	s.mu.Lock()
	if !s.ended {
		s.err = err
		s.ended = true
		close(s.events)
	}
	if !s.confirmed {
		close(s.settled)
	}
	s.mu.Unlock()
	s.cancel()
	close(s.done)
}
