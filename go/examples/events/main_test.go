package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestReplay(t *testing.T) {
	t.Parallel()
	s := newServer()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	c := fastmcptest.Connect(t, s, client.WithEventsExtension())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sub, err := c.SubscribeEvents(ctx, "bsky.mention", map[string]any{"subject": "did:example:alice"}, "0")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	select {
	case event := <-sub.Events():
		if !strings.Contains(string(event.Data), "Hello Alice") {
			t.Fatalf("got %+v", event)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
