package fastmcptest_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type GreetArgs struct {
	Name string `json:"name" jsonschema:"Who to greet"`
}

func greet(_ context.Context, in GreetArgs) (string, error) {
	if in.Name == "" {
		return "", fastmcp.Errorf("name must not be empty")
	}
	return "Hello, " + in.Name + "!", nil
}

func count(ctx context.Context, _ struct{}) (string, error) {
	fastmcp.Logger(ctx).Info("counting")
	fastmcp.Progress(ctx, 1, 2, "one")
	fastmcp.Progress(ctx, 2, 2, "two")
	return "done", nil
}

// newServer builds the server under test. The program's main calls it
// too, so the tests check the server the program serves.
func newServer() *fastmcp.Server {
	s := fastmcp.New("greeter")
	fastmcp.AddTool(s, "greet", greet, fastmcp.Description("Greet someone by name."))
	fastmcp.AddTool(s, "count", count, fastmcp.Description("Count to two, reporting progress."))
	return s
}

func TestGreet(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	got, err := client.CallToolAs[string](t.Context(), c, "greet", GreetArgs{Name: "Ada"})

	if err != nil || got != "Hello, Ada!" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestGreetRefusesAnEmptyName(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	_, err := c.CallTool(t.Context(), "greet", GreetArgs{})

	var toolErr *client.ToolCallError
	if !errors.As(err, &toolErr) || toolErr.Message != "name must not be empty" {
		t.Fatalf("got %v", err)
	}
}

func TestGreetReplies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args GreetArgs
		want string
	}{
		{"one word", GreetArgs{Name: "Ada"}, "Hello, Ada!"},
		{"two words", GreetArgs{Name: "Grace Hopper"}, "Hello, Grace Hopper!"},
		{"not ASCII", GreetArgs{Name: "Søren"}, "Hello, Søren!"},
	}
	c := fastmcptest.Connect(t, newServer())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := client.CallToolAs[string](t.Context(), c, "greet", tc.args)

			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestGreetDirectly(t *testing.T) {
	t.Parallel()

	got, err := greet(t.Context(), GreetArgs{Name: "Ada"})

	if err != nil || got != "Hello, Ada!" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestCountDirectly(t *testing.T) {
	t.Parallel()

	// Outside a request, Logger discards and Progress does nothing.
	got, err := count(t.Context(), struct{}{})

	if err != nil || got != "done" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestGreetOverEveryTransport(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, newServer())

			got, err := client.CallToolAs[string](t.Context(), c, "greet", GreetArgs{Name: "Ada"})

			if err != nil || got != "Hello, Ada!" {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestCountReportsProgress(t *testing.T) {
	t.Parallel()
	rec := fastmcptest.NewRecorder()
	c := fastmcptest.Connect(t, newServer(), rec.Options()...)

	if _, err := c.CallTool(t.Context(), "count", nil); err != nil {
		t.Fatal(err)
	}

	if err := rec.Wait(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	if got := rec.Progress(); len(got) != 2 || got[1].Message != "two" {
		t.Fatalf("got %+v", got)
	}
}

// This example is compiled but not run, because Connect needs a test's
// *testing.T. TestGreet in this package runs the same calls.
func ExampleConnect() {
	_ = func(t *testing.T) { //nolint:thelper // the body of a test function, not a helper
		c := fastmcptest.Connect(t, newServer())

		got, err := client.CallToolAs[string](t.Context(), c, "greet", GreetArgs{Name: "Ada"})

		if err != nil || got != "Hello, Ada!" {
			t.Fatalf("got %q, %v", got, err)
		}
	}
}

// This example is compiled but not run, because Transport.Connect needs a
// test's *testing.T. TestGreetOverEveryTransport in this package runs the
// same calls.
func ExampleTransports() {
	_ = func(t *testing.T) { //nolint:thelper // the body of a test function, not a helper
		for _, tr := range fastmcptest.Transports() {
			t.Run(tr.Name, func(t *testing.T) {
				t.Parallel()
				c := tr.Connect(t, newServer())

				got, err := client.CallToolAs[string](t.Context(), c, "greet", GreetArgs{Name: "Ada"})

				if err != nil || got != "Hello, Ada!" {
					t.Fatalf("got %q, %v", got, err)
				}
			})
		}
	}
}

func ExampleTransport() {
	for _, tr := range fastmcptest.Transports() {
		fmt.Println(tr.Name)
	}
	// Output:
	// memory
	// stdio
	// http
}

// This example is compiled but not run, because Connect needs a test's
// *testing.T. Two calls with one server give two clients of it.
func ExampleTransport_Connect() {
	_ = func(t *testing.T) { //nolint:thelper // the body of a test function, not a helper
		s := newServer()
		http := fastmcptest.Transports()[2]
		first := http.Connect(t, s)
		second := http.Connect(t, s)

		if _, err := first.CallTool(t.Context(), "greet", GreetArgs{Name: "Ada"}); err != nil {
			t.Fatal(err)
		}
		if _, err := second.CallTool(t.Context(), "greet", GreetArgs{Name: "Grace"}); err != nil {
			t.Fatal(err)
		}
	}
}

func ExampleRecorder() {
	rec := fastmcptest.NewRecorder()

	ctx := context.Background()
	c, err := client.Connect(ctx, newServer().InMemory(), rec.Options()...)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "count", nil); err != nil {
		log.Fatal(err)
	}
	// One log message and two progress notifications.
	if err := rec.Wait(ctx, 3); err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(rec.Logs()), len(rec.Progress()))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 1 2
}

func ExampleNewRecorder() {
	rec := fastmcptest.NewRecorder()
	fmt.Println(len(rec.Logs()), len(rec.Progress()))
	// Output: 0 0
}

func ExampleRecorder_Options() {
	rec := fastmcptest.NewRecorder()

	// The options set the client's log and progress handlers.
	ctx := context.Background()
	c, err := client.Connect(ctx, newServer().InMemory(), rec.Options()...)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "count", nil); err != nil {
		log.Fatal(err)
	}
	if err := rec.Wait(ctx, 3); err != nil {
		log.Fatal(err)
	}
	fmt.Println(rec.Logs()[0].Level)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: info
}

func ExampleRecorder_Logs() {
	rec := fastmcptest.NewRecorder()

	ctx := context.Background()
	c, err := client.Connect(ctx, newServer().InMemory(), rec.Options()...)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "count", nil); err != nil {
		log.Fatal(err)
	}
	if err := rec.Wait(ctx, 3); err != nil {
		log.Fatal(err)
	}
	for _, msg := range rec.Logs() {
		if data, ok := msg.Data.(map[string]any); ok {
			fmt.Println(msg.Level, data["msg"])
		}
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: info counting
}

func ExampleRecorder_Progress() {
	rec := fastmcptest.NewRecorder()

	ctx := context.Background()
	c, err := client.Connect(ctx, newServer().InMemory(), rec.Options()...)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "count", nil); err != nil {
		log.Fatal(err)
	}
	if err := rec.Wait(ctx, 3); err != nil {
		log.Fatal(err)
	}
	for _, p := range rec.Progress() {
		fmt.Printf("%g of %g: %s\n", p.Progress, p.Total, p.Message)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// 1 of 2: one
	// 2 of 2: two
}

func ExampleRecorder_Wait() {
	rec := fastmcptest.NewRecorder()

	ctx := context.Background()
	c, err := client.Connect(ctx, newServer().InMemory(), rec.Options()...)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "count", nil); err != nil {
		log.Fatal(err)
	}

	// Notifications arrive on their own goroutine, so they may still be
	// on their way when CallTool returns. Wait for all three.
	if err := rec.Wait(ctx, 3); err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(rec.Logs()) + len(rec.Progress()))

	// Wait gives up when its context ends.
	short, cancel := context.WithCancel(ctx)
	cancel()
	fmt.Println(rec.Wait(short, 4))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// 3
	// fastmcptest: 3 of 4 notifications arrived: context canceled
}
