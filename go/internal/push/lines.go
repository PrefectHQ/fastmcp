package push

import (
	"context"
	"io"
	"time"
)

// A LineWriter is the writer under the SDK's mcp.IOTransport for a stdio
// or in-memory connection. It serializes the SDK's writes, each one whole
// message line, with pushes, so no push splits a line.
type LineWriter struct {
	lock    writeLock
	w       io.WriteCloser
	timeout time.Duration
}

// NewLineWriter returns a LineWriter that writes to w, where a push waits
// at most timeout for the SDK's writes and other pushes.
func NewLineWriter(w io.WriteCloser, timeout time.Duration) *LineWriter {
	return &LineWriter{lock: newWriteLock(), w: w, timeout: timeout}
}

// Write writes p, one message line from the SDK.
func (l *LineWriter) Write(p []byte) (int, error) {
	l.lock.lock()
	defer l.lock.unlock()
	return l.w.Write(p)
}

// Close closes the underlying writer. It does not wait for a write in
// progress, so that closing can end a write to a client that stopped
// reading.
func (l *LineWriter) Close() error { return l.w.Close() }

// WithLineWriter returns ctx with l as the stream for pushes from the
// requests of the connection that ctx is passed to.
func WithLineWriter(ctx context.Context, l *LineWriter) context.Context {
	return withStream(ctx, l)
}

// push waits for the line at most the push timeout. The write itself has
// no deadline: a stdio pipe may not support one, and a line cut short
// would end the connection for the SDK's messages too.
func (l *LineWriter) push(ctx context.Context, p *Pusher, msg []byte) error {
	if err := l.lock.lockBy(ctx, time.Now().Add(l.timeout)); err != nil {
		return err
	}
	defer l.lock.unlock()
	if p.closed {
		return ErrClosed
	}
	_, err := l.w.Write(append(msg, '\n'))
	return err
}

func (l *LineWriter) close(p *Pusher) {
	l.lock.lock()
	defer l.lock.unlock()
	p.closed = true
}
