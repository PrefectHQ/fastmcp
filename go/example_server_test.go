package fastmcp_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleNew() {
	s := fastmcp.New("bookings")

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	fmt.Println(c.ServerInfo().Name, c.ProtocolVersion())
	_ = c.Close()
	// Output: bookings 2026-07-28
}

type BookingRequest struct {
	Room  string `json:"room" jsonschema:"The room to book"`
	Hours int    `json:"hours,omitempty" jsonschema:"How long, in hours" default:"1"`
}

func bookRoom(_ context.Context, in BookingRequest) (string, error) {
	return fmt.Sprintf("booked %s for %d hours", in.Room, in.Hours), nil
}

func newBookingServer() *fastmcp.Server {
	s := fastmcp.New("bookings",
		fastmcp.WithVersion("1.4.0"),
		fastmcp.WithInstructions("Check availability before you book a room."))
	fastmcp.AddTool(s, "book_room", bookRoom, fastmcp.Description("Book a meeting room."))
	return s
}

func ExampleServer() {
	s := newBookingServer()

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "book_room", BookingRequest{Room: "Ada"}))
	_ = c.Close()
	// Output: booked Ada for 1 hours <nil>
}

func ExampleServerOption() {
	opts := []fastmcp.ServerOption{fastmcp.WithVersion("1.4.0")}
	if os.Getenv("BOOKINGS_PUBLIC") != "" {
		opts = append(opts, fastmcp.WithMaskErrorDetails())
	}
	s := fastmcp.New("bookings", opts...)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	fmt.Println(c.ServerInfo().Version)
	_ = c.Close()
	// Output: 1.4.0
}

func ExampleWithVersion() {
	s := fastmcp.New("bookings", fastmcp.WithVersion("1.4.0"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	fmt.Println(c.ServerInfo().Name, c.ServerInfo().Version)
	_ = c.Close()
	// Output: bookings 1.4.0
}

func ExampleWithInstructions() {
	s := fastmcp.New("bookings",
		fastmcp.WithInstructions("Check availability before you book a room."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	fmt.Println(c.Session().InitializeResult().Instructions)
	_ = c.Close()
	// Output: Check availability before you book a room.
}

func ExampleWithLogger() {
	dropTime := func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: dropTime}))
	s := fastmcp.New("bookings", fastmcp.WithLogger(logger))

	fastmcp.AddTool(s, "book_room", bookRoom)
	fastmcp.AddTool(s, "book_room", bookRoom)
	// Output: level=WARN msg="fastmcp: replacing a component registered under the same key" kind=tool key=book_room
}

func ExampleServer_Logger() {
	dropTime := func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: dropTime}))
	s := fastmcp.New("bookings", fastmcp.WithLogger(logger))

	// An extension's background work logs where the server logs.
	s.Logger().Info("task finished", "task", "t1")
	// Output: level=INFO msg="task finished" task=t1
}

func ExampleWithEnv() {
	env := map[string]string{"FASTMCP_TRANSPORT": "sse"}
	s := fastmcp.New("bookings", fastmcp.WithEnv(func(key string) string { return env[key] }))

	fmt.Println(s.Run(context.Background()))
	// Output: fastmcp: FASTMCP_TRANSPORT is "sse"; want "stdio", "http", or "streamable-http"
}

func ExampleWithPushTimeout() {
	// A client that stops reading an event stream fails each push after
	// 30 seconds, instead of holding the subscription's handler.
	s := fastmcp.New("bookings", fastmcp.WithPushTimeout(30*time.Second))
	fastmcp.AddTool(s, "book_room", bookRoom)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(len(tools))
	_ = c.Close()
	// Output: 1
}

func ExampleWithCache() {
	s := fastmcp.New("bookings", fastmcp.WithCache(5*time.Minute, "public"))
	fastmcp.AddTool(s, "book_room", bookRoom)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	page, err := c.Session().ListTools(ctx, nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(page.TTLMs, page.CacheScope)
	_ = c.Close()
	// Output: 300000 public
}

func ExampleWithPageSize() {
	s := fastmcp.New("bookings", fastmcp.WithPageSize(2))
	for _, room := range []string{"ada", "grace", "hedy"} {
		fastmcp.AddTool(s, "book_"+room, bookRoom)
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	first, err := c.Session().ListTools(ctx, nil)
	if err != nil {
		panic(err)
	}
	all, err := c.ListTools(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(len(first.Tools), first.NextCursor != "", len(all))
	_ = c.Close()
	// Output: 2 true 3
}

type CheckoutApproval struct {
	Approve bool `json:"approve"`
}

// newCheckoutReplica builds one replica of a server that runs behind a
// load balancer. Every replica gets the same state key.
func newCheckoutReplica(key []byte) *fastmcp.Server {
	s := fastmcp.New("checkout", fastmcp.WithStateKey(key))
	fastmcp.AddTool(s, "refund", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.Elicit[CheckoutApproval](ctx, "approve", "Refund the order?")
		if err != nil {
			return "", err
		}
		return fmt.Sprint("refunded: ", answer.Value.Approve), nil
	})
	return s
}

func ExampleWithStateKey() {
	key := bytes.Repeat([]byte("k"), 32) // in production, from a secret store
	replicas := []http.Handler{newCheckoutReplica(key).Handler(), newCheckoutReplica(key).Handler()}
	var next atomic.Int64
	balancer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replicas[next.Add(1)%2].ServeHTTP(w, r)
	})
	web := httptest.NewServer(balancer)
	defer web.Close()

	ctx := context.Background()
	approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}
	c, err := client.Connect(ctx, client.HTTP(web.URL), client.WithElicitationHandler(approve))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "refund", nil))
	_ = c.Close()
	// Output: refunded: true <nil>
}

func ExampleWithStateTTL() {
	s := fastmcp.New("checkout", fastmcp.WithStateTTL(time.Hour))
	fastmcp.AddTool(s, "refund", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.Elicit[CheckoutApproval](ctx, "approve", "Refund the order?")
		if err != nil {
			return "", err
		}
		return fmt.Sprint("refunded: ", answer.Value.Approve), nil
	})

	ctx := context.Background()
	approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(approve))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "refund", nil))
	_ = c.Close()
	// Output: refunded: true <nil>
}

func ExampleServer_InMemory() {
	s := fastmcp.New("bookings")

	ctx := context.Background()
	early, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	fastmcp.AddTool(s, "book_room", bookRoom)

	late, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	for _, c := range []*client.Client{early, late} {
		tools, err := c.ListTools(ctx)
		fmt.Println(len(tools), err)
	}
	_ = early.Close()
	_ = late.Close()
	// Output:
	// 1 <nil>
	// 1 <nil>
}

func ExampleServer_MCP() {
	s := fastmcp.New("bookings")
	fastmcp.AddTool(s, "book_room", bookRoom)
	s.MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			fmt.Println("received", method)
			return next(ctx, method, req)
		}
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	if _, err := c.ListTools(ctx); err != nil {
		panic(err)
	}
	_ = c.Close()
	// Output:
	// received server/discover
	// received tools/list
}
