package redis

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/prefectlabs/fastmcp-go/events"
)

// EventLogOptions sets the Redis keys and retention of an [EventLog].
// The zero value uses Python FastMCP's RedisEventLog defaults.
type EventLogOptions struct {
	// Name prefixes the log's keys. The default is "fastmcp-events".
	Name string
	// MaxEvents limits each event type's stream. The default is 10,000.
	MaxEvents int64
}

// EventLog keeps an [events.Log] in Redis streams. Replicas that use the
// same database and name share events, cursors, source positions and leases.
type EventLog struct {
	client    *goredis.Client
	name      string
	maxEvents int64
}

var _ events.Log = (*EventLog)(nil)

// NewEventLog returns a log on client. The caller owns client and closes it.
// NewEventLog panics if MaxEvents is negative.
func NewEventLog(client *goredis.Client, opts EventLogOptions) *EventLog {
	if opts.MaxEvents < 0 {
		panic("store/redis: MaxEvents cannot be negative")
	}
	if opts.MaxEvents == 0 {
		opts.MaxEvents = 10_000
	}
	if opts.Name == "" {
		opts.Name = "fastmcp-events"
	}
	return &EventLog{client: client, name: opts.Name, maxEvents: opts.MaxEvents}
}

func (l *EventLog) key(name string) string { return l.name + ":events:" + name }

const streamStart = "0-0"

func (l *EventLog) info(ctx context.Context, name string) (*goredis.XInfoStream, error) {
	info, err := l.client.XInfoStream(ctx, l.key(name)).Result()
	if goredis.HasErrorPrefix(err, "no such key") {
		return &goredis.XInfoStream{LastGeneratedID: streamStart}, nil
	}
	return info, err
}

// Head returns the last ID generated for name, or "0-0" before its first event.
func (l *EventLog) Head(ctx context.Context, name string) (string, error) {
	info, err := l.info(ctx, name)
	if err != nil {
		return "", err
	}
	return info.LastGeneratedID, nil
}

// Append adds r to name's stream and trims the oldest events past MaxEvents.
func (l *EventLog) Append(ctx context.Context, name string, r events.Record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return l.client.XAdd(ctx, &goredis.XAddArgs{Stream: l.key(name), MaxLen: l.maxEvents, Values: map[string]any{"event": data}}).Err()
}

// Redis compares both parts of a stream ID as unsigned integers.
type streamID struct{ ms, seq uint64 }

func parseID(id string) (streamID, bool) {
	left, right, _ := strings.Cut(id, "-")
	ms, errMS := strconv.ParseUint(left, 10, 64)
	seq, errSeq := strconv.ParseUint(right, 10, 64)
	return streamID{ms, seq}, errMS == nil && errSeq == nil
}

func (id streamID) before(other streamID) bool {
	return id.ms < other.ms || id.ms == other.ms && id.seq < other.seq
}

func readStart(info *goredis.XInfoStream, cursor string, limit int64) (string, bool) {
	pos, ok := parseID(cursor)
	if !ok {
		return streamStart, true
	}
	last, _ := parseID(info.LastGeneratedID)
	if last.before(pos) {
		return info.LastGeneratedID, true
	}
	// Before Redis 7, XINFO omits entries-added. A full stream may have
	// been trimmed, so report a possible gap for an older cursor.
	trimmed := info.EntriesAdded > info.Length || info.EntriesAdded == 0 && info.Length >= limit
	first, _ := parseID(info.FirstEntry.ID)
	return cursor, trimmed && pos.before(first)
}

// Read returns at most count entries after cursor. A foreign cursor replays
// the retained entries, and a cursor ahead of the stream resumes at its head.
func (l *EventLog) Read(ctx context.Context, name, cursor string, count int) (events.LogRead, error) {
	from := cursor
	if _, ok := parseID(cursor); !ok {
		from = streamStart
	}
	count = max(count, 0)
	streams, err := l.client.XRead(ctx, &goredis.XReadArgs{
		Streams: []string{l.key(name)}, ID: from, Count: min(int64(count), math.MaxInt64-1) + 1, Block: -1,
	}).Result()
	if err != nil && !errors.Is(err, goredis.Nil) {
		return events.LogRead{}, err
	}
	// Check for trimming after XREAD. A concurrent trim can then report a
	// possible gap, but cannot hide one that affected this page.
	info, err := l.info(ctx, name)
	if err != nil {
		return events.LogRead{}, err
	}
	start, gap := readStart(info, cursor, l.maxEvents)
	read := events.LogRead{Start: start, Cursor: start, Truncated: gap}
	for _, stream := range streams {
		for _, msg := range stream.Messages {
			if len(read.Entries) == count {
				read.More = true
				break
			}
			r, decodeErr := decodeEvent(msg)
			if decodeErr != nil {
				return events.LogRead{}, decodeErr
			}
			read.Entries = append(read.Entries, events.LogEntry{Cursor: msg.ID, Record: r})
			read.Cursor = msg.ID
		}
	}
	return read, nil
}

func decodeEvent(msg goredis.XMessage) (events.Record, error) {
	raw, _ := msg.Values["event"].(string)
	var r events.Record
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&r); err != nil {
		return events.Record{}, err
	}
	if strings.Trim(raw[decoder.InputOffset():], " \t\r\n") != "" {
		return events.Record{}, errors.New("store/redis: trailing data after event")
	}
	if len(r.Data) == 0 || r.Data[0] != '{' {
		return events.Record{}, errors.New("store/redis: event data must be an object")
	}
	// Python allows both fields to be absent. Keep the ID stable on replay
	// and let events without a timestamp pass the subscriber's age filter.
	if r.ID == "" {
		r.ID = msg.ID
	}
	if r.Timestamp.IsZero() {
		r.Timestamp = time.Now().UTC()
	}
	return r, nil
}

// Wait blocks until a record follows cursor or ctx ends. An empty cursor
// waits for the next append.
func (l *EventLog) Wait(ctx context.Context, name, cursor string) error {
	if cursor == "" {
		cursor = "$"
	} else if _, ok := parseID(cursor); !ok {
		cursor = streamStart
	}
	// A blocking read needs its own connection so that even a one-connection
	// pool can append the event. Closing it interrupts XREAD on cancellation.
	opts := *l.client.Options()
	opts.PoolSize, opts.MinIdleConns, opts.MaxRetries = 1, 0, -1
	waiter := goredis.NewClient(&opts)
	closeWaiter := func() { _ = waiter.Close() }
	stop := context.AfterFunc(ctx, closeWaiter)
	defer func() {
		if stop() {
			closeWaiter()
		}
	}()
	err := waiter.XRead(ctx, &goredis.XReadArgs{Streams: []string{l.key(name)}, ID: cursor, Count: 1, Block: 0}).Err()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
