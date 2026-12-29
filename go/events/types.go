package events

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/PrefectHQ/fastmcp/go/internal/schema"
)

// A Type is an event type a server offers, whose events have payloads of
// type T. [Define] and [DefineFiltered] declare one. Its events come from
// [Type.Emit], directly or from a source (see [Extension.Source]), or from
// a reader set with [Type.SetReader].
type Type[T any] struct {
	reg *registration
}

// An Event is one occurrence of an event of payload type T, as a reader
// returns it or [Type.Emit] records it.
type Event[T any] struct {
	// ID is the upstream's stable identifier for the occurrence. Set it
	// whenever there is one: clients drop repeats by it, and an event
	// without one gets a new random ID each time it is read.
	ID string
	// Timestamp is when the event happened; the zero time means now.
	Timestamp time.Time
	// Data is the payload.
	Data T
	// Meta is the event's own _meta, or nil.
	Meta map[string]any
}

// A Poll is one read a reader serves: an events/poll, one round of an
// events/stream, or one round of webhook delivery.
type Poll struct {
	// Arguments are the subscription's arguments, checked against the
	// event type's argument schema, with defaults filled in.
	Arguments map[string]any
	// Cursor is where to read from. Empty means "start from now": return
	// no events, only the current position.
	Cursor string
	// MaxAge is the age of the oldest event the client wants, or zero for
	// any age.
	MaxAge time.Duration
	// MaxEvents is how many events the client wants at most, or zero for
	// no limit. A reader must return no more, with the cursor after the
	// last one it returns, and set HasMore when more remain. The server
	// drops the events of a longer batch past MaxEvents and reports a gap,
	// since the reader's cursor is after all of them.
	MaxEvents int
}

// A Batch is what a reader returns for one [Poll].
type Batch[T any] struct {
	// Events are the events after the poll's cursor, oldest first.
	Events []Event[T]
	// Cursor is the position after Events, which the client passes back
	// on its next poll. Leave it empty for an event type with no replay.
	Cursor string
	// Truncated reports that events between the poll's cursor and Events
	// were lost.
	Truncated bool
	// HasMore reports that more events are ready after Cursor.
	HasMore bool
	// NextPoll is how long the client waits before polling again, or zero
	// for the extension's poll interval.
	NextPoll time.Duration
}

// A Reader serves an event type from an upstream's history: it returns
// the events after poll.Cursor. An error that is a *jsonrpc.Error with
// [CodeNotFound], [CodeForbidden], or [CodeUnsupported] ends a stream or
// webhook subscription; any other error fails one read.
type Reader[T any] func(ctx context.Context, poll Poll) (Batch[T], error)

// A TypeOption configures an event type.
type TypeOption func(*typeConfig)

type typeConfig struct {
	description string
	meta        map[string]any
}

// Description sets what the event means and when it fires, as
// events/list shows it.
func Description(description string) TypeOption {
	return func(c *typeConfig) { c.description = description }
}

// Meta sets the event type's _meta in events/list.
func Meta(meta map[string]any) TypeOption {
	return func(c *typeConfig) { c.meta = maps.Clone(meta) }
}

// Define declares the event type name on x, with payloads of type T and
// no subscription arguments. T must encode to a JSON object. Define panics
// when name is empty or already declared, or when T has no object schema.
func Define[T any](x *Extension, name string, opts ...TypeOption) *Type[T] {
	reg := newRegistration[T](x, name, opts)
	x.add(reg)
	return &Type[T]{reg}
}

// DefineFiltered declares the event type name on x, with payloads of type
// T and subscription arguments of type A, a struct whose fields and tags
// give the argument schema as a tool's input does. filter runs for each
// event and subscription, and returns what that subscription receives:
// the event as is, a changed copy, or false to skip it, as a Python
// event model's for_subscription method does.
//
// ctx is the poll's or stream's request context, or, during webhook
// delivery, one that carries the subscriber, so [Subscriber] returns the
// caller either way, and a filter can keep each caller to its own events.
// An error fails the poll, or reaches a stream or webhook subscription as
// a reader's error does: a *jsonrpc.Error with code [CodeForbidden],
// [CodeNotFound], or [CodeUnsupported] ends it, and any other error
// reaches the client as an internal error.
//
// It panics as [Define] does, and when A has no object schema.
func DefineFiltered[T, A any](x *Extension, name string, filter func(ctx context.Context, event T, args A) (T, bool, error), opts ...TypeOption) *Type[T] {
	reg := newRegistration[T](x, name, opts)
	input, err := schema.ForInput[A]()
	if err != nil || !input.IsObject() {
		panic(fmt.Sprintf("events: event %q: the arguments must have an object schema: %v", name, err))
	}
	reg.input = input
	reg.filter = func(ctx context.Context, data, args json.RawMessage) (json.RawMessage, bool, error) {
		var event T
		if err := json.Unmarshal(data, &event); err != nil {
			return nil, false, err
		}
		var a A
		// args passed the schema, which was built from A.
		_ = json.Unmarshal(args, &a)
		out, keep, err := filter(ctx, event, a)
		if err != nil || !keep {
			return nil, false, err
		}
		raw, err := json.Marshal(out)
		return raw, true, err
	}
	x.add(reg)
	return &Type[T]{reg}
}

// Name returns the event type's name.
func (t *Type[T]) Name() string { return t.reg.name }

// An EmitOption sets a detail of one emitted event.
type EmitOption func(*Record)

// WithID sets the event's ID to the upstream's stable identifier, so a
// client that sees the occurrence twice can drop the repeat. Without it,
// Emit generates one.
func WithID(id string) EmitOption { return func(r *Record) { r.ID = id } }

// WithTimestamp sets when the event happened; the default is now.
func WithTimestamp(t time.Time) EmitOption { return func(r *Record) { r.Timestamp = t } }

// WithMeta sets the event's own _meta.
func WithMeta(meta map[string]any) EmitOption {
	return func(r *Record) { r.Meta = maps.Clone(meta) }
}

// Emit records that an event with payload happened, for every
// subscription that wants it: open streams of the type wake at once, and
// polls and webhook deliveries read it next time. Emit returns an error
// when the type has a reader, whose history is the upstream's, or when
// the log fails.
func (t *Type[T]) Emit(ctx context.Context, payload T, opts ...EmitOption) error {
	if t.reg.hasReader() {
		return fmt.Errorf("events: event %q is read from an upstream; Emit is for event types without a reader", t.reg.name)
	}
	data, err := encodeObject(payload)
	if err != nil {
		return fmt.Errorf("events: event %q: %w", t.reg.name, err)
	}
	r := Record{Data: data}
	for _, o := range opts {
		o(&r)
	}
	if r.ID == "" {
		r.ID = newEventID()
	}
	if r.Timestamp.IsZero() {
		r.Timestamp = time.Now()
	}
	r.Timestamp = r.Timestamp.UTC()
	if err := t.reg.log.Append(ctx, t.reg.name, r); err != nil {
		return fmt.Errorf("events: logging event %q: %w", t.reg.name, err)
	}
	t.reg.x.emitted()
	return nil
}

// SetReader serves the event type from an upstream's history with read,
// instead of from the extension's log. The extension checks the
// subscription's arguments first, and applies the type's filter to each
// event read. SetReader panics when the type already has a reader.
func (t *Type[T]) SetReader(read Reader[T]) {
	t.reg.setReader(func(ctx context.Context, p Poll) (rawBatch, error) {
		batch, err := read(ctx, p)
		if err != nil {
			return rawBatch{}, err
		}
		out := rawBatch{cursor: batch.Cursor, truncated: batch.Truncated, hasMore: batch.HasMore, nextPoll: batch.NextPoll}
		for _, e := range batch.Events {
			data, err := encodeObject(e.Data)
			if err != nil {
				return rawBatch{}, fmt.Errorf("events: event %q: %w", t.reg.name, err)
			}
			out.events = append(out.events, Record{ID: e.ID, Timestamp: e.Timestamp, Data: data, Meta: e.Meta})
		}
		return out, nil
	})
}

// encodeObject encodes v, which must be a JSON object.
func encodeObject(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || data[0] != '{' {
		return nil, fmt.Errorf("the payload must encode to a JSON object, not %s", data)
	}
	return data, nil
}

// newEventID returns a random event ID, as Python FastMCP's uuid4().hex.
func newEventID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// payloadSchema returns T's JSON schema, which must be an object's.
func payloadSchema[T any](name string) *jsonschema.Schema {
	s, err := schema.For[T]()
	if err != nil || !s.IsObject() {
		panic(fmt.Sprintf("events: event %q: the payload must have an object schema: %v", name, err))
	}
	return s.JSON()
}

// invalidArguments is the -32602 error for arguments an event type
// refuses.
func invalidArguments(msg string) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: msg}
}
