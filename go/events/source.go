package events

import (
	"context"
	"fmt"
	"time"
)

// The timing of source supervision, as Python FastMCP's.
const (
	// healthyRun is how long a source runs before it fails for its next
	// restart to back off from the start again.
	healthyRun = time.Minute
	// sourceLease is how long a lease on a source lasts without renewal.
	// The process that holds one renews it three times a period, and the
	// others check for a lapse as often.
	sourceLease  = 30 * time.Second
	firstBackoff = time.Second
	maxBackoff   = time.Minute
)

// A Feed is where a source keeps its place upstream, as Python FastMCP's
// EventFeed is.
type Feed struct {
	// Name is the source's name.
	Name string
	// Position is the last position the source saved, or "" the first time
	// it runs. Pass it upstream to resume from there.
	Position string
	log      Log
}

// SavePosition remembers where the source is upstream. Save after the
// events before it are emitted, so that a source that restarts emits
// each event at least once; clients drop repeats by event ID. Save during
// quiet stretches too, when the upstream gives a position without an
// event, so a restart does not resume from one the upstream no longer
// keeps.
func (f *Feed) SavePosition(ctx context.Context, position string) error {
	f.Position = position
	return f.log.SaveSourcePosition(ctx, f.Name, position)
}

// A SourceFunc listens to an outside stream that pushes events and keeps
// no history a reader could serve from a cursor, such as a message queue
// or an upstream's websocket, and records what it sees with [Type.Emit].
// It runs until ctx ends, and its error is logged.
type SourceFunc func(ctx context.Context, feed *Feed) error

type namedSource struct {
	name string
	run  SourceFunc
}

// Source registers run as the source name. The extension runs each source
// once, not once per subscriber, for the server's lifespan, and restarts
// it with a backoff whenever it fails or returns, passing it the last
// position it saved. Processes whose extensions share a [Log] take turns
// through it: one runs a source at a time, and another takes over if that
// one goes away. Source panics when name is empty or already registered.
func (x *Extension) Source(name string, run SourceFunc) {
	if name == "" {
		panic("events: a source's name is empty")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, s := range x.sources {
		if s.name == name {
			panic(fmt.Sprintf("events: a source named %q is already registered", name))
		}
	}
	x.sources = append(x.sources, namedSource{name, run})
}

// RunSources runs every source until ctx ends, outside the server's
// lifespan: for a worker process that feeds a shared log, while servers
// that run no work between requests serve clients [WithoutSources].
func (x *Extension) RunSources(ctx context.Context) {
	x.mu.Lock()
	sources := append([]namedSource(nil), x.sources...)
	x.mu.Unlock()
	done := make(chan struct{}, len(sources))
	for _, s := range sources {
		go func() {
			x.supervise(ctx, s)
			done <- struct{}{}
		}()
	}
	for range sources {
		<-done
	}
}

func (x *Extension) startSources(ctx context.Context) {
	x.goRun(func() { x.RunSources(ctx) })
}

// supervise runs s while this process holds its lease, until ctx ends.
func (x *Extension) supervise(ctx context.Context, s namedSource) {
	holder := newEventID()
	backoff := firstBackoff
	for ctx.Err() == nil {
		asked := time.Now()
		if !x.hold(ctx, s.name, holder, asked.Add(sourceLease)) {
			sleep(ctx, sourceLease/3)
			continue
		}
		started := time.Now()
		x.runSource(ctx, s, holder, asked.Add(sourceLease))
		if time.Since(started) >= healthyRun {
			backoff = firstBackoff
		}
		sleep(ctx, backoff)
		backoff = min(backoff*2, maxBackoff)
	}
}

// hold takes or renews the lease on name. It counts the lease as not
// held when the log fails, or cannot answer before deadline, when a lease
// held now would lapse anyway.
func (x *Extension) hold(ctx context.Context, name, holder string, deadline time.Time) bool {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	held, err := x.log.HoldSource(ctx, name, holder, sourceLease)
	if err != nil {
		x.logger.Error("events: could not hold the lease on an event source", "source", name, "error", err)
		return false
	}
	return held
}

// runSource runs s once, renewing its lease, until it returns or the
// lease is lost. expires is when the lease lapses unless renewed. A
// renewal that cannot finish by then stops the source, so it never runs
// past a lease another process may already have taken.
func (x *Extension) runSource(ctx context.Context, s namedSource, holder string, expires time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		for {
			// Renew a third of the way into the lease, counted from when it
			// was asked for, however long the answer took to arrive.
			if !sleep(ctx, time.Until(expires.Add(-sourceLease*2/3))) {
				return
			}
			asked := time.Now()
			if !x.hold(ctx, s.name, holder, expires) {
				if ctx.Err() == nil {
					x.logger.Warn("events: lost the lease on an event source; stopping it", "source", s.name)
				}
				cancel()
				return
			}
			expires = asked.Add(sourceLease)
		}
	}()
	position, err := x.log.SourcePosition(ctx, s.name)
	if err == nil {
		err = s.run(ctx, &Feed{Name: s.name, Position: position, log: x.log})
	}
	switch {
	case ctx.Err() != nil:
	case err != nil:
		x.logger.Error("events: an event source failed; restarting it", "source", s.name, "error", err)
	default:
		x.logger.Info("events: an event source returned; restarting it", "source", s.name)
	}
	cancel()
	<-renewed
}

// sleep waits for d, and reports false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
