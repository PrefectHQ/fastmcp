---
title: Testing
description: Test a server through a real client, in memory or over stdio and HTTP, with the fastmcptest package.
---

Test an MCP server the way a client uses it: list the tools, call one, and
check the schema, the result, and the errors the client receives. A test that calls a handler directly skips the parts most likely to
go wrong, such as the input schema built from a struct, argument validation,
and how a returned value turns into content.

The `fastmcptest` package connects a real `client.Client` to your server
inside the test process. Most tests connect in memory, which needs no ports,
no processes, and no sleeps, so they run in parallel and finish in
milliseconds. When behavior depends on the transport, the same test can run
over stdio and HTTP too.

## Build the server in one function

Put the server's construction in a function that the program's `main` and
the tests both call, so the tests check the server the program serves:

```go
type GreetArgs struct {
	Name string `json:"name" jsonschema:"Who to greet"`
}
```

```go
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
```

`main` then calls `newServer().Run(ctx)`, as [Running](running.md) shows.
Each test builds a fresh server, so tests share no state and can all call
`t.Parallel()`.

## Connect a client

`fastmcptest.Connect` connects a client to the server in memory and returns
it. It fails the test when the connection fails, and closes the client when
the test ends, so a test is a call and a check:

```go
func TestGreet(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	got, err := client.CallToolAs[string](t.Context(), c, "greet", GreetArgs{Name: "Ada"})

	if err != nil || got != "Hello, Ada!" {
		t.Fatalf("got %q, %v", got, err)
	}
}
```

A tool error reaches the client as a `*client.ToolCallError` (see
[Client](client.md)), so a test of a failure checks the message the client
sees:

```go
func TestGreetRefusesAnEmptyName(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	_, err := c.CallTool(t.Context(), "greet", GreetArgs{})

	var toolErr *client.ToolCallError
	if !errors.As(err, &toolErr) || toolErr.Message != "name must not be empty" {
		t.Fatalf("got %v", err)
	}
}
```

`Connect` takes client options after the server, for a test that needs the
client to answer [elicitation](elicitation.md) or collect notifications. Pass
`client.WithElicitationHandler` with a handler that returns the answer the test
needs.

### Table tests

One client can serve many subtests, because its methods are safe to call
from more than one goroutine. Connect once, then range over the cases:

```go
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
```

## Logs and progress

Log messages and progress notifications arrive on their own goroutine, so
they can still be on their way when the call that sent them returns. A
`fastmcptest.Recorder` collects them, and its `Wait` method blocks until a
given number have arrived, or until the context ends. Pass the recorder's
`Options()` to `Connect`:

```go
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
```

`Wait` counts log messages and progress notifications together. `Logs` and
`Progress` return what has arrived so far, in order of arrival. Use `Wait`
with the test's context rather than a sleep, so the test is as fast as the
server and fails with a clear message when a notification never comes.

## Every transport

`fastmcptest.Transports` returns three ways to reach a server:

| Name | What it runs |
| --- | --- |
| `memory` | The server's `InMemory` transport. |
| `stdio` | `Server.Run` on a pair of pipes, as a program serves stdio. |
| `http` | `Server.Handler` behind an `httptest.Server` on a free loopback port. |

Range over them to run one test on each. Each `Connect` serves the server
anew and stops serving when the test ends:

```go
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
```

Run a test over every transport when the behavior could differ between them,
such as request headers, which [`fastmcp.Headers`](context.md) returns only
over HTTP, or anything that depends on how a result is encoded on the wire.
For everything else, memory is enough.

## Call a handler directly

A handler is a plain Go function, so a unit test can call it without a
server:

```go
func TestGreetDirectly(t *testing.T) {
	t.Parallel()

	got, err := greet(t.Context(), GreetArgs{Name: "Ada"})

	if err != nil || got != "Hello, Ada!" {
		t.Fatalf("got %q, %v", got, err)
	}
}
```

This is useful for logic inside the handler, but it does not check the
schema, the validation, or the result the client receives. The request
functions from [Context](context.md) have no request to act on, so they do
nothing: `Logger` discards every record, `Progress` sends nothing, `State`
finds no value, and `Elicit` returns an error because it has no client to ask.

```go
func TestCountDirectly(t *testing.T) {
	t.Parallel()

	// Outside a request, Logger discards and Progress does nothing.
	got, err := count(t.Context(), struct{}{})

	if err != nil || got != "done" {
		t.Fatalf("got %q, %v", got, err)
	}
}
```

## Run the tests

```sh
go test -race -shuffle=on ./...
```

The race detector catches handlers that share state without a lock, and
shuffling catches tests that depend on each other's order.
