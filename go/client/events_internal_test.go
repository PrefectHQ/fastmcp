package client

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestAnEndedSubscriptionDropsLaterFrames(t *testing.T) {
	t.Parallel()
	_, cancel := context.WithCancel(t.Context())
	sub := &EventSubscription{events: make(chan *Event, 1), cancel: cancel}
	sub.stop(nil)

	sub.receive(0, "notifications/events/heartbeat", json.RawMessage(`{"cursor":"later"}`))

	if sub.Cursor() != "" {
		t.Fatalf("an ended subscription moved to %q", sub.Cursor())
	}
}

func TestEventsWithoutAnIDAreAllDelivered(t *testing.T) {
	t.Parallel()
	sub := &EventSubscription{events: make(chan *Event, 2), seen: map[string]bool{}, quiet: time.NewTimer(time.Hour)}
	defer sub.quiet.Stop()

	for range 2 {
		sub.receive(0, "notifications/events/event", json.RawMessage(`{"name":"e","cursor":"c"}`))
	}

	if len(sub.events) != 2 {
		t.Fatalf("delivered %d of 2", len(sub.events))
	}
}

func TestSchemaPositionsSkipAnythingButASchema(t *testing.T) {
	t.Parallel()
	schema := map[string]any{"properties": map[string]any{"a": true}, "allOf": []any{false}}

	if got := len(schemaPositions(schema)); got != 1 {
		t.Fatalf("got %d positions", got)
	}
}

func TestAHugeHeartbeatNeverMakesAStreamQuiet(t *testing.T) {
	t.Parallel()
	sub := &EventSubscription{settled: make(chan struct{}), quiet: time.NewTimer(time.Hour)}
	defer sub.quiet.Stop()

	sub.receive(0, "notifications/events/active", json.RawMessage(`{"cursor":"c0","heartbeatMs":3100000000000}`))

	if sub.quietLimit < time.Hour {
		t.Fatalf("the quiet limit is %v", sub.quietLimit)
	}
}
