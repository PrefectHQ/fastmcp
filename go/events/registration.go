package events

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// readChunk is how many logged events one poll reads at a time while it
// filters, as Python FastMCP's _READ_CHUNK is.
const readChunk = 500

// A registration is one event type, whatever its payload type: its
// listing, its argument schema and filter, and the log or reader its
// events come from.
type registration struct {
	x           *Extension
	name        string
	description string
	meta        map[string]any
	payload     *jsonschema.Schema
	log         Log
	// input checks the subscription arguments; nil when the type takes
	// none.
	input *schema.Schema
	// filter returns what one subscription receives of an event; nil when
	// every subscription receives every event.
	filter func(ctx context.Context, data, args json.RawMessage) (json.RawMessage, bool, error)

	mu     sync.Mutex
	reader func(ctx context.Context, p Poll) (rawBatch, error)
}

// A rawBatch is a batch with its payloads encoded.
type rawBatch struct {
	events    []Record
	cursor    string
	truncated bool
	hasMore   bool
	nextPoll  time.Duration
}

// A pollRequest is one read of an event type, as the wire asks for it.
type pollRequest struct {
	args      json.RawMessage
	cursor    string
	maxAgeMs  *int64
	maxEvents int
	// readerCap is the most events a reader's batch may hold, whatever
	// the reader returns, or zero for no cap. A reader's events have no
	// cursors of their own, so the events past it are dropped as a gap.
	readerCap int
}

func newRegistration[T any](x *Extension, name string, opts []TypeOption) *registration {
	if name == "" {
		panic("events: an event type's name is empty")
	}
	var cfg typeConfig
	for _, o := range opts {
		o(&cfg)
	}
	return &registration{
		x:           x,
		name:        name,
		description: cfg.description,
		meta:        cfg.meta,
		payload:     payloadSchema[T](name),
		log:         x.log,
	}
}

func (r *registration) setReader(read func(context.Context, Poll) (rawBatch, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader != nil {
		panic(fmt.Sprintf("events: event %q already has a reader", r.name))
	}
	r.reader = read
}

func (r *registration) readerFunc() func(context.Context, Poll) (rawBatch, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reader
}

func (r *registration) hasReader() bool { return r.readerFunc() != nil }

// eventType is an event type as events/list lists it.
type eventType struct {
	Name          string             `json:"name"`
	Description   string             `json:"description,omitempty"`
	Delivery      []string           `json:"delivery"`
	InputSchema   *jsonschema.Schema `json:"inputSchema,omitempty"`
	PayloadSchema *jsonschema.Schema `json:"payloadSchema,omitempty"`
	Meta          map[string]any     `json:"_meta,omitempty"`
}

func (r *registration) descriptor(push, webhook bool) eventType {
	delivery := []string{"poll"}
	if push {
		delivery = append(delivery, "push")
	}
	if webhook {
		delivery = append(delivery, "webhook")
	}
	et := eventType{Name: r.name, Description: r.description, Delivery: delivery, PayloadSchema: r.payload, Meta: r.meta}
	if r.input != nil {
		et.InputSchema = r.input.JSON()
	}
	return et
}

// inputSchema returns the argument schema, or nil, for the header check.
func (r *registration) inputSchema() any {
	if r.input == nil {
		return nil
	}
	return r.input.JSON()
}

// arguments checks a subscription's arguments and returns them with the
// schema's defaults filled in, as -32602 when they do not fit.
func (r *registration) arguments(raw json.RawMessage) (json.RawMessage, error) {
	if r.input == nil {
		var args map[string]json.RawMessage
		if err := json.Unmarshal(raw, &args); err == nil && len(args) > 0 {
			return nil, invalidArguments(fmt.Sprintf("%s takes no arguments, got %s", r.name, strings.Join(slices.Sorted(maps.Keys(args)), ", ")))
		}
		return json.RawMessage("{}"), nil
	}
	applied, err := r.input.Apply(raw)
	if err != nil {
		return nil, invalidArguments(fmt.Sprintf("Invalid arguments for %s: %v", r.name, err))
	}
	return applied, nil
}

// deliver returns what a subscription with args receives of rec.
func (r *registration) deliver(ctx context.Context, rec Record, args json.RawMessage) (Record, bool, error) {
	if r.filter == nil {
		return rec, true, nil
	}
	data, keep, err := r.filter(ctx, rec.Data, args)
	if err != nil || !keep {
		return Record{}, false, err
	}
	rec.Data = data
	return rec, true, nil
}

// poll reads the events after p.cursor that a subscription with p.args
// receives. It checks the arguments first, even on a poll that reads
// nothing.
func (r *registration) poll(ctx context.Context, p pollRequest) (rawBatch, error) {
	args, err := r.arguments(p.args)
	if err != nil {
		return rawBatch{}, err
	}
	if read := r.readerFunc(); read != nil {
		return r.fromReader(ctx, read, p, args)
	}
	if p.cursor == "" {
		head, err := r.log.Head(ctx, r.name)
		return rawBatch{cursor: head}, err
	}
	var floor time.Time
	if p.maxAgeMs != nil {
		floor = time.Now().Add(-millis(*p.maxAgeMs))
	}
	var events []Record
	cursor, truncated := p.cursor, false
	for {
		read, err := r.log.Read(ctx, r.name, cursor, readChunk)
		if err != nil {
			return rawBatch{}, err
		}
		truncated = truncated || read.Truncated
		before := read.Start
		for _, e := range read.Entries {
			if p.maxEvents > 0 && len(events) >= p.maxEvents {
				// Resume at the first event this batch did not look at.
				return rawBatch{events: events, cursor: before, hasMore: true, truncated: truncated}, nil
			}
			before = e.Cursor
			if p.maxAgeMs != nil && e.Record.Timestamp.Before(floor) {
				truncated = true
				continue
			}
			delivered, keep, err := r.deliver(ctx, e.Record, args)
			if err != nil {
				return rawBatch{}, err
			}
			if keep {
				events = append(events, delivered)
			}
		}
		cursor = read.Cursor
		if !read.More {
			return rawBatch{events: events, cursor: cursor, truncated: truncated}, nil
		}
	}
}

func (r *registration) fromReader(ctx context.Context, read func(context.Context, Poll) (rawBatch, error), p pollRequest, args json.RawMessage) (rawBatch, error) {
	poll := Poll{Cursor: p.cursor, MaxEvents: p.maxEvents}
	// args passed the schema, so it is an object.
	_ = json.Unmarshal(args, &poll.Arguments)
	if p.maxAgeMs != nil {
		poll.MaxAge = millis(*p.maxAgeMs)
	}
	batch, err := read(ctx, poll)
	if err != nil {
		return rawBatch{}, err
	}
	if p.readerCap > 0 && len(batch.events) > p.readerCap {
		// The reader's cursor is after its whole batch, and the events
		// in between have none of their own, so the rest cannot be kept
		// for later: they are dropped, and the gap is reported, so one
		// read never holds or sends more than the cap.
		r.x.logger.WarnContext(ctx, "events: a reader returned more events than asked for, and the rest were dropped",
			"event", r.name, "cap", p.readerCap, "returned", len(batch.events))
		batch.events = batch.events[:p.readerCap]
		batch.truncated = true
	}
	kept := batch.events[:0]
	for _, e := range batch.events {
		delivered, keep, err := r.deliver(ctx, e, args)
		if err != nil {
			return rawBatch{}, err
		}
		if keep {
			kept = append(kept, delivered)
		}
	}
	batch.events = kept
	return batch, nil
}

// wait returns nil once an event after cursor may be ready, or ctx's
// error when ctx ends first. Nothing is emitted into a reader's type, so
// its wait lasts until ctx ends.
func (r *registration) wait(ctx context.Context, cursor string) error {
	if r.hasReader() {
		<-ctx.Done()
		return ctx.Err()
	}
	return r.log.Wait(ctx, r.name, cursor)
}

// millis returns ms milliseconds as a time.Duration, or the longest
// Duration when ms is more than one holds, about 292 years, which a
// multiplication would wrap to a negative.
func millis(ms int64) time.Duration {
	if ms > math.MaxInt64/int64(time.Millisecond) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms) * time.Millisecond
}
