package push_test

import (
	"bytes"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// basicWriter is an http.ResponseWriter with none of the optional methods
// http.ResponseController looks for, so flushing and write deadlines are
// not supported through it. It records what reaches it.
type basicWriter struct {
	mu     sync.Mutex
	header http.Header
	// status is the code of the first WriteHeader call, or 0 when the
	// first Write committed an implicit 200.
	status int
	// committed is a copy of the header as it was when the response was
	// committed, which is what the client receives.
	committed http.Header
	writes    [][]byte
	// failWrite, when set, is the error every Write returns.
	failWrite error
}

func newBasicWriter() *basicWriter { return &basicWriter{header: http.Header{}} }

func (w *basicWriter) Header() http.Header { return w.header }

func (w *basicWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.commitLocked(code)
}

func (w *basicWriter) commitLocked(code int) {
	if w.committed == nil {
		w.status = code
		w.committed = maps.Clone(w.header)
	}
}

func (w *basicWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.commitLocked(0)
	if w.failWrite != nil {
		return 0, w.failWrite
	}
	w.writes = append(w.writes, bytes.Clone(p))
	return len(p), nil
}

// body returns everything written so far.
func (w *basicWriter) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(bytes.Join(w.writes, nil))
}

// writeList returns each Write call's bytes, in order.
func (w *basicWriter) writeList() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, len(w.writes))
	for i, p := range w.writes {
		out[i] = string(p)
	}
	return out
}

// statusCode returns the status the client receives.
func (w *basicWriter) statusCode() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// contentType returns the Content-Type the client receives.
func (w *basicWriter) contentType() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.committed.Get("Content-Type")
}

// flushingWriter is a basicWriter that also flushes and takes write
// deadlines, as net/http's own writer does. It records each flush and
// each deadline.
type flushingWriter struct {
	*basicWriter
	flushes   int
	deadlines []time.Time
	failFlush error
}

func newFlushingWriter() *flushingWriter {
	return &flushingWriter{basicWriter: newBasicWriter()}
}

func (w *flushingWriter) FlushError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushes++
	return w.failFlush
}

func (w *flushingWriter) SetWriteDeadline(t time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadlines = append(w.deadlines, t)
	return nil
}

func (w *flushingWriter) deadlineList() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.deadlines)
}

func (w *flushingWriter) flushCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flushes
}

// sseBlock is one block of an SSE body: its event name, its data, or the
// text of a comment block.
type sseBlock struct {
	event, data, comment string
}

// errMalformedSSE reports text that is not a whole SSE block.
var errMalformedSSE = errors.New("not a whole SSE block")

// parseSSE splits an SSE body into its blocks, and fails on anything that
// is not a whole block of event, data, and comment lines.
func parseSSE(body string) ([]sseBlock, error) {
	if body == "" {
		return nil, nil
	}
	if !strings.HasSuffix(body, "\n\n") {
		return nil, errMalformedSSE
	}
	var blocks []sseBlock
	for raw := range strings.SplitSeq(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		var b sseBlock
		for line := range strings.SplitSeq(raw, "\n") {
			switch {
			case strings.HasPrefix(line, ":"):
				b.comment += line
			case strings.HasPrefix(line, "event: "):
				b.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				b.data = strings.TrimPrefix(line, "data: ")
			default:
				return nil, errMalformedSSE
			}
		}
		blocks = append(blocks, b)
	}
	return blocks, nil
}
