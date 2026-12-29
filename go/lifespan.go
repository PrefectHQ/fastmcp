package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// A lifespanPart is one extension or provider whose Start and Stop the
// server calls, with the name its errors give it.
type lifespanPart struct {
	name string
	lifespan
}

type lifespan interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// lifespanParts returns the registered extensions, in registration order,
// followed by the providers, in the order they were added. Python FastMCP
// enters its extensions' lifespans before its providers' and exits them in
// reverse.
func (s *Server) lifespanParts() []lifespanPart {
	s.mu.Lock()
	defer s.mu.Unlock()
	parts := make([]lifespanPart, 0, len(s.extensions)+len(s.providers))
	for _, e := range s.extensions {
		parts = append(parts, lifespanPart{fmt.Sprintf("extension %q", e.id), e.Extension})
	}
	for _, p := range s.providers {
		parts = append(parts, lifespanPart{fmt.Sprintf("provider %T", p), p})
	}
	return parts
}

// Start starts every extension registered on s, in registration order,
// and then every provider added to it, in the order they were added. It
// returns the first error; when one fails, Start stops the ones it
// started, in reverse order. Calling Start again before [Server.Shutdown]
// does nothing. A provider added after Start is not started until the
// next Start. When s is mounted on another server, starting that server
// starts s too, and s's lifespan runs until both s's own Shutdown and the
// Shutdown of every parent that started it have run.
//
// When a Shutdown is in progress, Start waits for it to finish, and
// returns ctx's error if ctx ends first.
//
// [Server.Run] calls Start and Shutdown itself. A program that serves
// [Server.Handler] or [Server.InMemory] calls Start before it serves and
// Shutdown after it stops, so that extensions and providers with a
// lifespan, such as a task worker or a proxy's connection, run.
func (s *Server) Start(ctx context.Context) error {
	return s.underLife(ctx, func() error {
		if err := s.startParts(ctx); err != nil {
			return err
		}
		s.selfHeld = true
		return nil
	})
}

// startParts starts the extensions and providers, unless they are running.
// The caller holds the life lock.
func (s *Server) startParts(ctx context.Context) error {
	if s.started != nil {
		return nil
	}
	started := []lifespanPart{}
	for _, part := range s.lifespanParts() {
		if err := part.Start(ctx); err != nil {
			err = fmt.Errorf("fastmcp: starting %s: %w", part.name, err)
			return errors.Join(err, stopAll(context.WithoutCancel(ctx), started))
		}
		started = append(started, part)
	}
	s.started = started
	s.everStarted.Store(true)
	s.shutDown.Store(false)
	s.stop.reset()
	return nil
}

// warnUnlessStarted logs, the first time it is called, that the server has
// an extension of the application's but Start has never succeeded, so the
// extension's Start has not run. The first request that Handler serves
// and the first connection InMemory makes call it, because the program
// that serves them starts the lifespan, possibly after it builds them, and
// one that forgets
// gets an extension with no worker, connection, or store behind it. The
// skills extension has nothing to start, and Run starts the lifespan
// itself.
func (s *Server) warnUnlessStarted() {
	if s.everStarted.Load() || !s.hasApplicationExtension() {
		return
	}
	if s.warnedNotStarted.CompareAndSwap(false, true) {
		s.logger().Warn("fastmcp: the server has extensions, but Start was never called, so their Start never ran; " +
			"call Server.Start before serving Handler or InMemory, and Server.Shutdown after")
	}
}

func (s *Server) hasApplicationExtension() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.extensions, func(e registeredExtension) bool {
		_, internal := e.Extension.(skillsExtension)
		return !internal
	})
}

// Shutdown waits for every handler of s to return, then stops what
// [Server.Start] started, in reverse order: the providers, then the
// extensions. It returns their errors joined, and does nothing when
// nothing is started. A program that serves [Server.Handler] calls it
// after its HTTP server has shut down. When s is mounted on a server that
// started it and has not shut down, Shutdown waits for the handlers and
// leaves the extensions and providers running for that server.
//
// When ctx ends before the handlers return, Shutdown stops waiting, stops
// the providers and extensions anyway with ctx, and returns ctx's error
// joined with theirs, as [http.Server.Shutdown] stops waiting for its
// connections.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.underLife(ctx, func() error {
		if s.started == nil {
			return nil
		}
		s.selfHeld = false
		// A parent that started s still serves it, so s's in-process calls
		// keep working, and its parts keep running, until that parent
		// lets go.
		if s.parentHolds > 0 {
			return s.waitForHandlers(ctx)
		}
		s.shutDown.Store(true)
		s.stop.stop()
		waitErr := s.waitForHandlers(ctx)
		err := stopAll(ctx, s.started)
		s.started = nil
		return errors.Join(waitErr, err)
	})
}

// holdForParent starts s for a parent it is mounted on, unless it is
// running, and counts the parent as a holder of its lifespan.
func (s *Server) holdForParent(ctx context.Context) error {
	return s.underLife(ctx, func() error {
		if err := s.startParts(ctx); err != nil {
			return err
		}
		s.parentHolds++
		return nil
	})
}

// releaseForParent drops a parent's hold on s's lifespan, and stops s when
// no holder is left.
func (s *Server) releaseForParent(ctx context.Context) error {
	return s.underLife(ctx, func() error {
		s.parentHolds--
		if s.parentHolds > 0 || s.selfHeld {
			return nil
		}
		s.shutDown.Store(true)
		err := stopAll(ctx, s.started)
		s.started = nil
		return err
	})
}

// underLife runs f holding the life lock, or returns ctx's error if ctx
// ends before the lock is free.
func (s *Server) underLife(ctx context.Context, f func() error) error {
	if err := s.lockLife(ctx); err != nil {
		return err
	}
	defer s.unlockLife()
	return f()
}

// lockLife takes the lock that serializes Start and Shutdown, or returns
// ctx's error if ctx ends first. The lock is a channel, not a mutex, so
// that a Start called during a long Shutdown can give up. A free lock is
// taken even when ctx has ended, so that Shutdown with an ended ctx still
// stops what is running.
func (s *Server) lockLife(ctx context.Context) error {
	select {
	case s.life <- struct{}{}:
	case <-ctx.Done():
		select {
		case s.life <- struct{}{}:
		default:
			return ctx.Err()
		}
	}
	return nil
}

func (s *Server) unlockLife() { <-s.life }

// stopAll stops each part in reverse order and joins their errors.
func stopAll(ctx context.Context, started []lifespanPart) error {
	var errs []error
	for _, part := range slices.Backward(started) {
		if err := part.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("fastmcp: stopping %s: %w", part.name, err))
		}
	}
	return errors.Join(errs...)
}
