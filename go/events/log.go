package events

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A Record is one emitted event as a [Log] keeps it.
type Record struct {
	// ID is the event's identifier, the same on every delivery.
	ID string `json:"event_id"`
	// Timestamp is when the event happened.
	Timestamp time.Time `json:"timestamp"`
	// Data is the event's payload, a JSON object.
	Data json.RawMessage `json:"data"`
	// Meta is the event's own _meta, or nil.
	Meta map[string]any `json:"meta,omitempty"`
}

// A LogEntry is one record a [Log] read returned, with the cursor just
// after it.
type LogEntry struct {
	Cursor string
	Record Record
}

// A LogRead is one read from a [Log], in order.
type LogRead struct {
	// Entries are the records read, each with the cursor after it.
	Entries []LogEntry
	// Start is the cursor just before the first entry, and Cursor the one
	// after the last.
	Start, Cursor string
	// Truncated reports that the log could not start where it was asked
	// to, because the cursor is older than what the log still holds or
	// came from another log, so events may have been skipped.
	Truncated bool
	// More reports that the read stopped at its count with entries left.
	More bool
}

// A Log is where emitted events are kept between [Type.Emit] and the polls
// and streams that read them: an ordered, bounded log per event type, as
// Python FastMCP's EventLog is. It also keeps each source's upstream
// position, and the lease that lets one process at a time run a source.
// A cursor is an opaque string the log hands out. [NewMemoryLog] returns
// the default, which lives in one process.
//
// A Log is used from many goroutines at once.
type Log interface {
	// Head returns the cursor after everything logged for name so far.
	Head(ctx context.Context, name string) (string, error)
	// Append adds r to the end of name's log.
	Append(ctx context.Context, name string, r Record) error
	// Read returns up to count records logged for name after cursor.
	Read(ctx context.Context, name, cursor string, count int) (LogRead, error)
	// Wait returns nil once name's log holds a record after cursor, at
	// once if it already does, or ctx's error when ctx ends first. An
	// empty cursor waits for the next record appended.
	Wait(ctx context.Context, name, cursor string) error
	// SourcePosition returns the upstream position source last saved, or
	// "" when it has saved none.
	SourcePosition(ctx context.Context, source string) (string, error)
	// SaveSourcePosition remembers source's upstream position.
	SaveSourcePosition(ctx context.Context, source, position string) error
	// HoldSource takes or renews the lease to run source for ttl, and
	// reports whether holder has it, so that of the processes sharing the
	// log, one at a time runs each source.
	HoldSource(ctx context.Context, source, holder string, ttl time.Duration) (bool, error)
}

// DefaultBuffer is how many events per type the default [MemoryLog]
// keeps, as Python FastMCP's emit_buffer is.
const DefaultBuffer = 1000

// A MemoryLog is a [Log] that keeps the last events of each type in this
// process, as Python FastMCP's InMemoryEventLog does. Its cursors are
// scoped to the process: after a restart, or on another replica, a
// client's old cursor is answered from the oldest event the log holds,
// with Truncated set.
type MemoryLog struct {
	max int

	mu        sync.Mutex
	buffers   map[string]*buffer
	positions map[string]string
	leases    map[string]lease
}

type buffer struct {
	epoch string
	// entries holds the last records, oldest first, and next is the
	// position the next record gets.
	entries []positioned
	next    int
	// changed is closed, and replaced, when a record is appended.
	changed chan struct{}
}

type positioned struct {
	pos    int
	record Record
}

type lease struct {
	holder string
	until  time.Time
}

// NewMemoryLog returns a [MemoryLog] that keeps the last size events of
// each type. It panics when size is less than 1.
func NewMemoryLog(size int) *MemoryLog {
	if size < 1 {
		panic("events: a memory log keeps at least 1 event per type")
	}
	return &MemoryLog{
		max:       size,
		buffers:   map[string]*buffer{},
		positions: map[string]string{},
		leases:    map[string]lease{},
	}
}

// buffer returns name's buffer, made on first use. The caller holds l.mu.
func (l *MemoryLog) buffer(name string) *buffer {
	b, ok := l.buffers[name]
	if !ok {
		b = &buffer{epoch: newEpoch(), changed: make(chan struct{})}
		l.buffers[name] = b
	}
	return b
}

// newEpoch returns a random prefix for one buffer's cursors, so a cursor
// from another process or buffer is recognized as foreign.
func newEpoch() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (b *buffer) cursor(pos int) string { return b.epoch + "-" + strconv.Itoa(pos) }

// Head returns the cursor after the last event of name.
func (l *MemoryLog) Head(_ context.Context, name string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buffer(name)
	return b.cursor(b.next), nil
}

// Append adds r to name's log, dropping the oldest event when the log is
// full, and wakes every wait on name.
func (l *MemoryLog) Append(_ context.Context, name string, r Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buffer(name)
	b.entries = append(b.entries, positioned{b.next, r})
	if len(b.entries) > l.max {
		// A copy, so the dropped records do not stay reachable through the
		// slice's backing array.
		b.entries = append([]positioned(nil), b.entries[len(b.entries)-l.max:]...)
	}
	b.next++
	close(b.changed)
	b.changed = make(chan struct{})
	return nil
}

// start returns the first position after cursor, and whether events were
// skipped to get there. The caller holds l.mu.
func (b *buffer) start(cursor string) (int, bool) {
	oldest := b.next
	if len(b.entries) > 0 {
		oldest = b.entries[0].pos
	}
	i := strings.LastIndexByte(cursor, '-')
	if i < 0 || cursor[:i] != b.epoch {
		return oldest, true
	}
	pos, err := strconv.Atoi(cursor[i+1:])
	switch {
	case err != nil || pos < 0:
		return oldest, true
	case pos > b.next:
		return b.next, true
	case pos < oldest:
		return oldest, true
	}
	return pos, false
}

// Read returns up to count events of name after cursor.
func (l *MemoryLog) Read(_ context.Context, name, cursor string, count int) (LogRead, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buffer(name)
	start, truncated := b.start(cursor)
	read := LogRead{Start: b.cursor(start), Cursor: b.cursor(start), Truncated: truncated}
	for _, e := range b.entries {
		if e.pos < start {
			continue
		}
		if len(read.Entries) == count {
			read.More = true
			break
		}
		read.Entries = append(read.Entries, LogEntry{b.cursor(e.pos + 1), e.record})
		read.Cursor = b.cursor(e.pos + 1)
	}
	return read, nil
}

// Wait returns once name's log holds an event after cursor, or when ctx
// ends. Any cursor other than the head, including one from another
// process, counts as having events after it.
func (l *MemoryLog) Wait(ctx context.Context, name, cursor string) error {
	l.mu.Lock()
	b := l.buffer(name)
	changed, head := b.changed, b.cursor(b.next)
	l.mu.Unlock()
	if cursor != "" && cursor != head {
		return nil
	}
	select {
	case <-changed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SourcePosition returns the position source last saved, or "".
func (l *MemoryLog) SourcePosition(_ context.Context, source string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.positions[source], nil
}

// SaveSourcePosition remembers source's position.
func (l *MemoryLog) SaveSourcePosition(_ context.Context, source, position string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.positions[source] = position
	return nil
}

// HoldSource gives holder the lease on source for ttl, unless another
// holder's lease has not run out.
func (l *MemoryLog) HoldSource(_ context.Context, source, holder string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if current, ok := l.leases[source]; ok && current.holder != holder && current.until.After(now) {
		return false, nil
	}
	l.leases[source] = lease{holder, now.Add(ttl)}
	return true, nil
}
