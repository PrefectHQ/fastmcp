package file

import (
	"context"
	"errors"
	"os"
	"time"
)

// One stable file outside the collection directories coordinates mutations
// across processes. Never unlink it. A waiter may still hold the old inode
// when the next writer opens it. Closing the descriptor releases the lock,
// including when a process dies.
const (
	lockName    = ".fastmcp-put-if-absent.lock"
	lockTimeout = 10 * time.Second
)

func (s *Store) lock(ctx context.Context) (*os.File, error) {
	f, err := s.root.OpenFile(lockName, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, wrapError(err)
	}
	if err := waitForLock(ctx, f); err != nil {
		_ = f.Close()
		return nil, wrapError(err)
	}
	return f, nil
}

func waitForLock(ctx context.Context, f *os.File) error {
	ctx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	for ctx.Err() == nil {
		if err := tryLock(f); !errors.Is(err, errLockBusy) {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Millisecond):
		}
	}
	return ctx.Err()
}
