package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// newEventServer returns a server with the events extension of
// events_test.go. Its "builds" stream sends events 1 to the argument
// count, with event n at cursor "c<n>", and stays open; "finite" sends
// one event and ends; "revoked" ends with an error; "flood" sends more
// events than a subscription holds. "polled" offers only polls: from
// cursor "p0", events 1 and 2 at cursor "p2".
func newEventServer() *fastmcp.Server {
	s := fastmcp.New("events", fastmcp.WithExtension(eventFeed{}))
	if err := s.Start(context.Background()); err != nil {
		log.Fatal(err)
	}
	return s
}

func ExampleClient_SubscribeEvents() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "builds", map[string]any{"count": 2}, "")
	if err != nil {
		log.Fatal(err)
	}
	for range 2 {
		event := <-sub.Events()
		fmt.Println(event.Name, string(event.Data), event.Cursor)
	}
	sub.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// builds {"n":1} c1
	// builds {"n":2} c2
}

func ExampleEvent() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "finite", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	event := <-sub.Events()
	fmt.Println(event.ID, event.Timestamp, string(event.Data))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 1 2026-12-10T00:00:00Z {"n":1}
}

func ExampleEventSubscription() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "finite", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	// Events closes when the subscription ends.
	for event := range sub.Events() {
		fmt.Println(event.Name, event.Cursor)
	}
	fmt.Println(sub.Err())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// finite c1
	// <nil>
}

func ExampleEventSubscription_Events() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "builds", map[string]any{"count": 3}, "")
	if err != nil {
		log.Fatal(err)
	}
	for event := range sub.Events() {
		fmt.Println(event.ID)
		if event.ID == "3" {
			break
		}
	}
	sub.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// 1
	// 2
	// 3
}

func ExampleEventSubscription_Done() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "revoked", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	<-sub.Done()
	fmt.Println(sub.Err() != nil)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}

func ExampleEventSubscription_Cursor() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	first, err := c.SubscribeEvents(ctx, "finite", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	for range first.Events() {
	}

	// The next subscription starts where the first one stopped.
	next, err := c.SubscribeEvents(ctx, "builds", nil, first.Cursor())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(first.Cursor(), next.Cursor())
	next.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: hb hb
}

func ExampleEvent_cursor() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	first, err := c.SubscribeEvents(ctx, "builds", map[string]any{"count": 3}, "")
	if err != nil {
		log.Fatal(err)
	}
	handled := <-first.Events()
	first.Close()

	// While events wait unread, resume after the last event handled.
	next, err := c.SubscribeEvents(ctx, "builds", map[string]any{"count": 3}, handled.Cursor)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("resumed after", handled.Cursor)
	next.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: resumed after c1
}

func ExampleEventSubscription_Truncated() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	// The server no longer holds the events after the cursor "gone".
	sub, err := c.SubscribeEvents(ctx, "builds", nil, "gone")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(sub.Truncated())
	sub.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}

func ExampleEventSubscription_Err() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "revoked", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	<-sub.Done()
	fmt.Println(sub.Err())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: forbidden
}

func ExampleEventSubscription_Close() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "builds", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	sub.Close()
	_, open := <-sub.Events()
	fmt.Println(open, sub.Err())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: false <nil>
}

func ExampleErrEventBacklogFull() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	// The reader takes no events while the server sends 1025.
	sub, err := c.SubscribeEvents(ctx, "flood", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	<-sub.Done()
	fmt.Println(errors.Is(sub.Err(), client.ErrEventBacklogFull), sub.Cursor())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true c1024
}

func ExampleWithEventsExtension() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "finite", nil, "")
	if err != nil {
		log.Fatal(err)
	}
	for event := range sub.Events() {
		fmt.Println(event.Name, string(event.Data))
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: finite {"n":1}
}

func ExampleErrEventsNotNegotiated() {
	ctx := context.Background()
	// Without WithEventsExtension, the client does not declare the events
	// extension.
	c, err := client.Connect(ctx, newEventServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.SubscribeEvents(ctx, "finite", nil, "")
	fmt.Println(errors.Is(err, client.ErrEventsNotNegotiated))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}

func ExampleClient_ListEvents() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	types, err := c.ListEvents(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, et := range types {
		if et.Name == "builds" || et.Name == "polled" {
			fmt.Println(et.Name, et.Delivery)
		}
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// builds [poll push]
	// polled [poll]
}

func ExampleEventType() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	// The event type "polled" offers no push delivery, so the subscription
	// polls.
	sub, err := c.SubscribeEvents(ctx, "polled", nil, "p0")
	if err != nil {
		log.Fatal(err)
	}
	for range 2 {
		event := <-sub.Events()
		fmt.Println(event.ID, event.Cursor)
	}
	sub.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// 1 p0
	// 2 p2
}
