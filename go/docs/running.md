---
title: Running
description: Build a server with its options, then serve it over stdio or Streamable HTTP, on its own or inside your own HTTP server.
---

A server is only useful once a client can reach it. Desktop hosts usually
start a server as a subprocess and talk to it over standard input and
output. Remote and shared servers listen on HTTP. FastMCP for Go serves
both from the same `*fastmcp.Server`, and lets the environment pick between
them, so one binary works in both places.

## The server object

`fastmcp.New` returns a server. The name you give it is what clients see in
the discover result, and the server binds the request state it seals to
that name (see [Request state](#request-state)). Options after the name
configure the rest:

| Option | What it sets |
| --- | --- |
| `WithVersion` | The version clients see. The default is this module's version. |
| `WithInstructions` | Text that tells a model how to use the server. |
| `WithLogger` | The `*slog.Logger` for the server's own messages. The default is `slog.Default()`. |
| `WithMaskErrorDetails` | Hides handler error messages from clients; see [Tools](tools.md). |
| `WithPageSize` | The most items in one page of a list result. |
| `WithCache` | The cache lifetime and scope that results advertise. |
| `WithStateKey`, `WithStateTTL` | How request state is sealed; see [Request state](#request-state). |
| `WithEnv` | The function the server reads environment variables with. The default is `os.Getenv`. |

Register tools, resources, and prompts on the server after `New`. Putting
that in one function, often called `newServer`, lets `main` serve the
server and your tests connect to the same server in memory:

```go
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
```

```go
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
```

Tools, resources, and prompts can be added at any time, also while the
server is serving. Clients that connect afterwards see them:

```go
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
```

`InMemory` returns a transport that connects a client to the server within
the process, which is what [Testing](testing.md) uses.

### Instructions and version

Instructions and the version travel to the client in the discover result:

```go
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
```

### The server's own log

The server writes its own messages to the logger from `WithLogger`: a
warning when a component replaces another under the same name, the original
error when `WithMaskErrorDetails` hides it from a client, and the URL when
HTTP starts. These messages stay on the server. To send log messages to the
client, use `fastmcp.Logger` in a handler; see [Context](context.md).

```go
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
```

When the server runs over stdio, standard output carries the protocol, so
nothing else may write to it. `slog.Default()` writes to standard error,
which is safe.

## Serving with Run

`Run` serves the server until its context ends, and then returns nil. It
installs no signal handler, so pass it a context from
`signal.NotifyContext` that ends on both `os.Interrupt` and
`syscall.SIGTERM`. Ctrl-C sends the interrupt. Docker, Kubernetes, and
systemd stop a process with SIGTERM, and a program that does not catch it
exits at once, without the wait that [Shutting down](#shutting-down)
describes. The [Quickstart](quickstart.md) has a complete `main`.

With no options, `Run` serves stdio on standard input and output, and
returns when the client closes its end, once it has answered every request
it read before then, so a request piped in with `echo` gets its response.
These environment variables select HTTP instead:

| Variable | Meaning | Default |
| --- | --- | --- |
| `FASTMCP_TRANSPORT` | `stdio`, `http`, or `streamable-http` | `stdio` |
| `FASTMCP_HOST` | The address HTTP listens on | `127.0.0.1` |
| `FASTMCP_PORT` | The port HTTP listens on | `8000` |
| `FASTMCP_STREAMABLE_HTTP_PATH` | The MCP endpoint | `/mcp` |

So the same binary serves HTTP when you start it like this:

```sh
FASTMCP_TRANSPORT=http FASTMCP_PORT=9000 ./notes
```

Any other transport name is an error, which `Run` returns before it serves
anything. `WithEnv` replaces `os.Getenv`, which is how this example sets a
variable without changing the process environment:

```go
func ExampleWithEnv() {
	env := map[string]string{"FASTMCP_TRANSPORT": "sse"}
	s := fastmcp.New("bookings", fastmcp.WithEnv(func(key string) string { return env[key] }))

	fmt.Println(s.Run(context.Background()))
	// Output: fastmcp: FASTMCP_TRANSPORT is "sse"; want "stdio", "http", or "streamable-http"
}
```

## HTTP

Over HTTP, `Run` serves Streamable HTTP at the endpoint path and answers
404 Not Found on every other path. The server is stateless: each request
stands alone, with no session to keep, so any replica can answer any
request.

The default address is the loopback interface, so a server you start on
your laptop is not reachable from the network. Set `FASTMCP_HOST=0.0.0.0`
to listen on every interface, for example in a container.

To call a running server from a terminal, use the `fastmcp` command from
Python FastMCP 4.2.8 or later, which speaks 2026-07-28. `uvx` runs it
without installing it. For the [Quickstart](quickstart.md)'s unit
converter, served over HTTP on the default address:

```sh
uvx fastmcp list http://127.0.0.1:8000/mcp
uvx fastmcp call http://127.0.0.1:8000/mcp convert_length value=1 from=mi to=km
```

With `--command ./unit-converter` in place of the URL, `fastmcp` starts
the server as a subprocess and talks to it over stdio. The MCP Inspector
2.18.0 speaks only the 2025 revisions, so this server refuses it over both
transports; [Protocol](protocol.md) explains the refusal.

The handler refuses two kinds of request that a web page in a browser can
send. It refuses cross-origin browser requests, and it refuses a request
that reaches a loopback address with a `Host` header that is not a loopback
name, which is what a DNS rebinding attack sends.

A client that runs in a web page served from another origin, such as
`http://localhost:6274`, is cross-origin too. `fastmcp.TrustedOrigins`
lets the origins you name through, and `fastmcp.WithHandlerOptions` passes
it to the handler `Run` builds:

```go
func ExampleWithHandlerOptions() {
	s := fastmcp.New("notes")
	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, fastmcp.WithListener(ln),
			fastmcp.WithHandlerOptions(fastmcp.TrustedOrigins("http://localhost:6274")))
	}()

	fmt.Println(originStatus("http://"+ln.Addr().String()+"/mcp", "http://localhost:6274"))
	stop()
	fmt.Println(<-done)
	// Output:
	// allowed
	// <nil>
}
```

Three options override the environment. `fastmcp.HTTP` serves HTTP on an
address. With port 0 the system picks a free port, and `Run` logs the URL
it serves, which this example reads from the log:

```go
func ExampleHTTP() {
	// Port 0 picks a free port, and Run logs the URL it serves.
	logs, logWriter := io.Pipe()
	s := fastmcp.New("notes", fastmcp.WithLogger(slog.New(slog.NewJSONHandler(logWriter, nil))))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, fastmcp.HTTP("127.0.0.1:0")) }()

	var line struct {
		URL string `json:"url"`
	}
	decoder := json.NewDecoder(logs)
	for line.URL == "" {
		if err := decoder.Decode(&line); err != nil {
			panic(err)
		}
	}
	go func() { _, _ = io.Copy(io.Discard, logs) }()

	c, err := client.Connect(ctx, client.HTTP(line.URL))
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	stop()
	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}
```

`fastmcp.WithListener` serves HTTP on a listener you opened yourself. `Run`
closes it when it returns. The endpoint path still comes from the
environment:

```go
func ExampleWithListener() {
	env := map[string]string{"FASTMCP_STREAMABLE_HTTP_PATH": "/notes/mcp"}
	s := fastmcp.New("notes", fastmcp.WithEnv(func(key string) string { return env[key] }))

	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, fastmcp.WithListener(ln)) }()

	c, err := client.Connect(ctx, client.HTTP("http://"+ln.Addr().String()+"/notes/mcp"))
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	stop()
	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}
```

### Shutting down

When the context ends, `Run` stops accepting requests and waits for the
ones in progress. `fastmcp.ShutdownTimeout` sets how long it waits; the
default is 5 seconds. Requests still running then are cut off, their
handlers' contexts end, and `Run` returns an error that wraps
`context.DeadlineExceeded`. `Run` does not return while any handler is
still running, so once it returns, the program can close what its handlers
use, such as a database. A handler that ignores its context delays `Run`
until it returns, and `Run` logs `fastmcp: waiting for handlers to return`
while it waits:

```go
func ExampleShutdownTimeout() {
	started := make(chan struct{})
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "export_notes", func(ctx context.Context, _ struct{}) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})

	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, fastmcp.WithListener(ln), fastmcp.ShutdownTimeout(10*time.Millisecond)) }()

	c, err := client.Connect(ctx, client.HTTP("http://"+ln.Addr().String()+"/mcp"))
	if err != nil {
		panic(err)
	}
	go func() { _, _ = c.CallTool(context.Background(), "export_notes", nil) }()
	<-started

	stop()
	err = <-done
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
	_ = c.Close()
	// Output: true
}
```

### Inside your own HTTP server

When the server is one part of a larger program, mount `Handler` on your
own mux instead of calling `Run`. It applies the same cross-origin and
`Host` checks, and takes the same options, such as `TrustedOrigins`. Your
program then owns the listener, TLS, middleware, and shutdown:

```go
func ExampleServer_Handler() {
	s := fastmcp.New("notes")
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	web := httptest.NewServer(mux)
	defer web.Close()

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL+"/mcp"))
	if err != nil {
		panic(err)
	}

	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()
	// Output: notes
}
```

## Stdio

`fastmcp.WithIO` serves stdio on a reader and a writer you choose, in
place of standard input and output. `Run` closes both when it returns.
This example connects a client over two pipes:

```go
func ExampleWithIO() {
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ctx := context.Background()
	done := make(chan error, 1)
	go func() { done <- fastmcp.New("notes").Run(ctx, fastmcp.WithIO(serverIn, serverOut)) }()

	c, err := client.Connect(ctx, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}
```

## Request state

A call that asks for input, as described in
[Elicitation](elicitation.md), sends the client a sealed request state,
which the client sends back with its answers. The server seals that state
with a secret. By default, the secret comes from the
`FASTMCP_REQUEST_STATE_KEY` environment variable, and when that is not set
the server makes a random secret for the life of the process.

A random secret is fine for one process. Behind a load balancer it is not:
the retry can reach a replica that did not seal the state, and that replica
cannot open it. Give every replica the same secret of at least 32 bytes,
with `fastmcp.WithStateKey` or the environment variable. Use random bytes,
such as the output of `openssl rand -hex 32`: a 32-character passphrase has
far less entropy than 32 random bytes. `New` panics on a shorter secret.
That includes an empty one given to `WithStateKey`, so
`WithStateKey([]byte(os.Getenv("MY_KEY")))` with the variable unset fails at
start instead of giving each replica its own random secret. An empty
`FASTMCP_REQUEST_STATE_KEY` counts as unset. `Handler` logs a warning when
the secret is random.

This example puts two replicas behind a handler that sends requests to them
in turn, so the retry reaches the other replica:

```go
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
	approve := func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}
	c, err := client.Connect(ctx, client.HTTP(web.URL), client.WithElicitation(approve))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "refund", nil))
	_ = c.Close()
	// Output: refunded: true <nil>
}
```

`fastmcp.WithStateTTL` sets how long sealed state stays valid; the default
is 10 minutes. A user who takes longer to answer gets the error
`Invalid or expired requestState`, and the client has to start the call
again.

## Caching and pagination

`fastmcp.WithCache` sets the `ttlMs` and `cacheScope` fields that 2026-07-28
results carry, on the discover result, the list methods, and
`resources/read`. A client may reuse such a result until the time runs out.
The scope is `"public"` when every caller gets the same answer, and
`"private"` when the answer depends on the caller:

```go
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
```

`fastmcp.WithPageSize` sets how many items one page of a list result holds.
The FastMCP for Go client's list methods follow the cursor and return every
item:

```go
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
```

## The SDK server

FastMCP for Go is built on the official
[Go SDK](https://github.com/modelcontextprotocol/go-sdk). `MCP` returns the
SDK's `*mcp.Server` for anything this package does not wrap, such as SDK
middleware:

```go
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
```

Calling `MCP` counts as starting to serve, because the caller can connect
the SDK server to a transport directly. Once a server is serving, adding a
skill panics, so add skills before you call `MCP`, `Handler`, `Run`, or
`InMemory`; see [Skills](skills.md).
