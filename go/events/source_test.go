package events_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/events"
)

// startExtension starts x and stops it when the test ends.
func startExtension(t *testing.T, x *events.Extension) {
	t.Helper()
	if err := x.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Stop(context.Background()) })
}

func TestASourceRestartsFromThePositionItSaved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := events.New(events.WithLogger(discard))
		deploys := events.Define[deployed](x, "deploy")
		positions := make(chan string, 2)
		x.Source("ci", func(ctx context.Context, feed *events.Feed) error {
			positions <- feed.Position
			if feed.Position != "" {
				<-ctx.Done()
				return nil
			}
			if err := deploys.Emit(ctx, deployed{"api"}); err != nil {
				return err
			}
			if err := feed.SavePosition(ctx, "build-1"); err != nil {
				return err
			}
			return errors.New("upstream hung up")
		})
		startExtension(t, x)

		first, second := <-positions, <-positions

		if first != "" || second != "build-1" {
			t.Fatalf("positions %q then %q", first, second)
		}
	})
}

func TestAFailingSourceBacksOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := events.New(events.WithLogger(discard))
		started := time.Now()
		var mu sync.Mutex
		var runs []time.Duration
		x.Source("ci", func(context.Context, *events.Feed) error {
			mu.Lock()
			defer mu.Unlock()
			runs = append(runs, time.Since(started))
			return nil
		})
		startExtension(t, x)

		time.Sleep(10 * time.Second)

		mu.Lock()
		defer mu.Unlock()
		if want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second}; !slices.Equal(runs, want) {
			t.Fatalf("runs at %v, want %v", runs, want)
		}
	})
}

func TestAHealthySourceRestartsWithoutTheBackoffItBuiltUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := events.New(events.WithLogger(discard))
		started := time.Now()
		var mu sync.Mutex
		var runs []time.Duration
		x.Source("ci", func(context.Context, *events.Feed) error {
			mu.Lock()
			runs = append(runs, time.Since(started))
			n := len(runs)
			mu.Unlock()
			if n == 3 {
				time.Sleep(time.Minute)
			}
			return nil
		})
		startExtension(t, x)

		time.Sleep(time.Minute + 5*time.Second)

		mu.Lock()
		defer mu.Unlock()
		// Backoffs of 1s and 2s, a run of a minute, then 1s again.
		if want := []time.Duration{0, time.Second, 3 * time.Second, 64 * time.Second}; !slices.Equal(runs, want) {
			t.Fatalf("runs at %v, want %v", runs, want)
		}
	})
}

// blockingSource returns a source that counts its runs and runs until
// its context ends.
func blockingSource(running *atomic.Int64) events.SourceFunc {
	return func(ctx context.Context, _ *events.Feed) error {
		running.Add(1)
		defer running.Add(-1)
		<-ctx.Done()
		return ctx.Err()
	}
}

func TestProcessesSharingALogRunASourceOneAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := events.NewMemoryLog(10)
		var running atomic.Int64
		first := events.New(events.WithLog(log), events.WithLogger(discard))
		first.Source("ci", blockingSource(&running))
		second := events.New(events.WithLog(log), events.WithLogger(discard))
		second.Source("ci", blockingSource(&running))
		startExtension(t, first)
		synctest.Wait()
		startExtension(t, second)

		time.Sleep(time.Minute)
		together := running.Load()
		_ = first.Stop(t.Context())
		time.Sleep(time.Minute)

		if together != 1 || running.Load() != 1 {
			t.Fatalf("%d sources ran together, and %d after the first process stopped", together, running.Load())
		}
	})
}

// flakyLog is a memory log whose leases fail once failing is set.
type flakyLog struct {
	*events.MemoryLog
	failing atomic.Bool
}

func (l *flakyLog) HoldSource(ctx context.Context, source, holder string, ttl time.Duration) (bool, error) {
	if l.failing.Load() {
		return false, errors.New("log unreachable")
	}
	return l.MemoryLog.HoldSource(ctx, source, holder, ttl)
}

func (l *flakyLog) SourcePosition(ctx context.Context, source string) (string, error) {
	if l.failing.Load() {
		return "", errors.New("log unreachable")
	}
	return l.MemoryLog.SourcePosition(ctx, source)
}

func TestASourceStopsWhenItsLeaseCannotBeRenewed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := &flakyLog{MemoryLog: events.NewMemoryLog(10)}
		x := events.New(events.WithLog(log), events.WithLogger(discard))
		stopped := make(chan time.Duration, 1)
		started := time.Now()
		x.Source("ci", func(ctx context.Context, _ *events.Feed) error {
			<-ctx.Done()
			stopped <- time.Since(started)
			return nil
		})
		startExtension(t, x)
		synctest.Wait()

		log.failing.Store(true)

		// The first renewal comes a third of the way into the lease.
		if got := <-stopped; got != 10*time.Second {
			t.Fatalf("the source stopped after %v, want 10s", got)
		}
	})
}

func TestASourceIsNotRunWhileItsPositionCannotBeRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := &flakyLog{MemoryLog: events.NewMemoryLog(10)}
		log.failing.Store(true)
		x := events.New(events.WithLog(log), events.WithLogger(discard))
		var running atomic.Int64
		x.Source("ci", blockingSource(&running))
		startExtension(t, x)

		time.Sleep(time.Minute)

		if running.Load() != 0 {
			t.Fatal("the source ran without a lease")
		}
	})
}

func TestSourcesRunOutsideTheServerWhenItDoesNotRunThem(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := events.New(events.WithoutSources())
		var running atomic.Int64
		x.Source("ci", blockingSource(&running))
		startExtension(t, x)
		synctest.Wait()
		withServer := running.Load()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			x.RunSources(ctx)
			close(done)
		}()
		synctest.Wait()
		inWorker := running.Load()

		cancel()
		<-done

		if withServer != 0 || inWorker != 1 || running.Load() != 0 {
			t.Fatalf("ran %d with the server, %d in the worker, %d after", withServer, inWorker, running.Load())
		}
	})
}

func TestStopGivesUpWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := events.New()
		release := make(chan struct{})
		x.Source("stuck", func(context.Context, *events.Feed) error {
			<-release
			return nil
		})
		startExtension(t, x)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err := x.Stop(ctx)
		close(release)

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Stop = %v, want the context's error", err)
		}
	})
}

func TestBadRegistrationsPanic(t *testing.T) {
	t.Parallel()
	cases := map[string]func(x *events.Extension){
		"empty source name":     func(x *events.Extension) { x.Source("", nil) },
		"duplicate source":      func(x *events.Extension) { x.Source("ci", nil); x.Source("ci", nil) },
		"empty event name":      func(x *events.Extension) { events.Define[deployed](x, "") },
		"duplicate event":       func(x *events.Extension) { events.Define[deployed](x, "d"); events.Define[deployed](x, "d") },
		"payload not an object": func(x *events.Extension) { events.Define[string](x, "d") },
		"arguments not an object": func(x *events.Extension) {
			events.DefineFiltered(x, "d", func(_ context.Context, d deployed, _ int) (deployed, bool, error) { return d, true, nil })
		},
		"second reader": func(x *events.Extension) {
			d := events.Define[deployed](x, "d")
			read := func(context.Context, events.Poll) (events.Batch[deployed], error) {
				return events.Batch[deployed]{}, nil
			}
			d.SetReader(read)
			d.SetReader(read)
		},
		"negative poll interval": func(*events.Extension) { events.New(events.WithPollInterval(-time.Second)) },
	}
	for name, register := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			register(events.New())
		})
	}
}
