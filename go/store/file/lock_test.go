package file

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/store"
)

func TestContendedMutationsRespectTheirDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		first := must.Value(New(dir))
		defer func() { _ = first.Close() }()
		second := must.Value(New(dir))
		defer func() { _ = second.Close() }()
		value := json.RawMessage(`{}`)
		must.OK(first.Put(t.Context(), "c", "k", value, store.NoExpiry))
		held := must.Value(first.lock(t.Context()))
		defer func() { _ = held.Close() }()
		start := time.Now()
		_, err := second.PutIfPresent(t.Context(), "c", "k", value, time.Minute)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != lockTimeout {
			t.Fatalf("waited %v and got %v", time.Since(start), err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = second.Delete(ctx, "c", "k")
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestAnUnavailableLockStopsMutations(t *testing.T) {
	t.Parallel()
	s := must.Value(New(t.TempDir()))
	defer func() { _ = s.Close() }()
	value := json.RawMessage(`{}`)
	must.OK(s.root.Mkdir(lockName, 0o700))
	must.OK(s.root.Mkdir("c", 0o700))
	expired := must.Value(json.Marshal(store.Entry{Value: value, ExpiresAt: time.Unix(1, 0)}))
	must.OK(s.root.WriteFile("c/k.json", expired, 0o600))
	must.OK(s.Cull(t.Context()))
	if _, err := s.root.Stat("c/k.json"); err != nil {
		t.Fatal(err)
	}
	putErr := s.Put(t.Context(), "c", "k", value, store.NoExpiry)
	_, deleteErr := s.Delete(t.Context(), "c", "k")
	if putErr == nil || deleteErr == nil {
		t.Fatalf("put %v, delete %v", putErr, deleteErr)
	}
}

func TestLockReportsFileErrors(t *testing.T) {
	t.Parallel()
	f := must.Value(os.CreateTemp(t.TempDir(), "lock"))
	must.OK(f.Close())
	if err := waitForLock(t.Context(), f); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock on a closed file returned %v", err)
	}
}
