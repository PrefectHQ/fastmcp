package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/events"
)

func record(id string) events.Record {
	return events.Record{ID: id, Timestamp: time.Now(), Data: json.RawMessage(`{}`)}
}

func TestAMemoryLogNeedsRoomForOneEvent(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("NewMemoryLog(0) did not panic")
		}
	}()
	events.NewMemoryLog(0)
}

func TestAMemoryLogReadStopsAtItsCount(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := events.NewMemoryLog(10)
	start, _ := log.Head(ctx, "deploy")
	for _, id := range []string{"a", "b", "c"} {
		_ = log.Append(ctx, "deploy", record(id))
	}

	read, err := log.Read(ctx, "deploy", start, 2)

	if err != nil || len(read.Entries) != 2 || !read.More || read.Start != start || read.Cursor != read.Entries[1].Cursor {
		t.Fatalf("read = %+v, %v", read, err)
	}
	if read.Entries[0].Record.ID != "a" || read.Truncated {
		t.Fatalf("read = %+v", read)
	}
}

func TestAMemoryLogWaitReturnsOnceAnEventIsAfterTheCursor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		log := events.NewMemoryLog(10)
		head, _ := log.Head(ctx, "deploy")
		_ = log.Append(ctx, "deploy", record("a"))
		waited := make(chan error, 1)
		go func() { waited <- log.Wait(ctx, "deploy", "") }()
		synctest.Wait()
		_ = log.Append(ctx, "deploy", record("b"))

		if err := <-waited; err != nil {
			t.Fatalf("Wait for the next event: %v", err)
		}
		if err := log.Wait(ctx, "deploy", head); err != nil {
			t.Fatalf("Wait behind the head: %v", err)
		}
	})
}

func TestAMemoryLogWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := events.NewMemoryLog(10)
		head, _ := log.Head(t.Context(), "deploy")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		if err := log.Wait(ctx, "deploy", head); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Wait = %v, want the deadline", err)
		}
	})
}

func TestAMemoryLogKeepsSourcePositions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := events.NewMemoryLog(10)
	before, _ := log.SourcePosition(ctx, "ci")

	_ = log.SaveSourcePosition(ctx, "ci", "build-9")
	after, err := log.SourcePosition(ctx, "ci")

	if before != "" || after != "build-9" || err != nil {
		t.Fatalf("positions %q then %q, %v", before, after, err)
	}
}

func TestAMemoryLogLeasesASourceToOneHolderAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		log := events.NewMemoryLog(10)
		hold := func(holder string) bool {
			held, _ := log.HoldSource(ctx, "ci", holder, time.Minute)
			return held
		}

		first, other, renewed := hold("a"), hold("b"), hold("a")
		time.Sleep(time.Minute)
		lapsed := hold("b")

		if !first || other || !renewed || !lapsed {
			t.Fatalf("first %v, other %v, renewed %v, after the lapse %v", first, other, renewed, lapsed)
		}
	})
}
