package push

import (
	"context"
	"fmt"
	"os"
	"time"
)

// DefaultTimeout is the push timeout when the server sets none. A client
// that stops reading fills the connection's buffers, and a push then
// fails instead of waiting, with the stream's lock or for it, until the
// client reads again.
const DefaultTimeout = 10 * time.Second

// A writeLock serializes the writes to one stream. It is a one-slot
// channel, as go-sdk's own connection lock is, so that a push waiting
// behind a stalled write can give up when its context ends or its time
// runs out. A sync.Mutex cannot be waited on that way.
type writeLock chan struct{}

func newWriteLock() writeLock { return make(writeLock, 1) }

func (l writeLock) lock() { l <- struct{}{} }

func (l writeLock) unlock() { <-l }

// lockBy takes the lock, unless ctx ends or deadline passes first.
func (l writeLock) lockBy(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case l <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("push: the stream stayed busy past the push timeout: %w", os.ErrDeadlineExceeded)
	}
}
