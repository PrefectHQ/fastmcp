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
| `WithMaskErrorDetails` | Hides handler error messages from clients; see [Tools](tools.md). Without it, `FASTMCP_MASK_ERROR_DETAILS` decides. |
| `WithServerCard` | The [Server Card](server-cards.md) that HTTP publishes. |
| `WithPageSize` | The most items in one page of a list result. |
| `WithCache` | The cache lifetime and scope that results advertise. |
| `WithStateKey`, `WithStateTTL` | How request state is sealed; see [Request state](#request-state). |
| `WithEnv` | The function the server reads environment variables with. The default is `os.Getenv`. |
| `WithPushTimeout` | How long a notification pushed on a request's stream, such as an event stream's, may take before it fails. The default is 10 seconds. |
| `WithOnDuplicate` | What happens when a component is added under a name or URI already taken; see [Duplicate names](#duplicate-names). |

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

### Duplicate names

A tool, resource, resource template, prompt, or skill added under a name or
URI that one of the same kind already has replaces the earlier one, and
the server logs a warning, as Python FastMCP's default `on_duplicate="warn"`
does. `WithOnDuplicate` chooses another behavior: `DuplicateReplace`
replaces without the warning, `DuplicateIgnore` keeps the earlier
component, and `DuplicateError` panics and keeps the earlier component.
Lists are sorted by name or URI, so a replacement is listed where the
component it replaced was. Adds on one server run one at a time, so of
two concurrent adds of one name under `DuplicateError`, one panics.

```go
// greetingFrom returns a server with two tools named greet, added in
// order, and the text its greet tool returns.
func greetingFrom(b fastmcp.DuplicateBehavior) string {
	s := fastmcp.New("greeter", fastmcp.WithOnDuplicate(b))
	fastmcp.AddTool(s, "greet", func(context.Context, struct{}) (string, error) { return "hello", nil })
	fastmcp.AddTool(s, "greet", func(context.Context, struct{}) (string, error) { return "howdy", nil })

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	text, err := client.CallToolAs[string](ctx, c, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	return text
}

func ExampleWithOnDuplicate() {
	fmt.Println(greetingFrom(fastmcp.DuplicateReplace))
	fmt.Println(greetingFrom(fastmcp.DuplicateIgnore))
	// Output:
	// howdy
	// hello
}
```

### The server's own log

The server writes its own messages to the logger from `WithLogger`: a
warning when a component replaces another under the same name, the original
error when `WithMaskErrorDetails` hides it from a client, and the URL when
HTTP starts. These messages stay on the server. To send log messages to the
client, use `fastmcp.Logger` in a handler; see [Context](context.md).
`s.Logger()` returns the server's logger, for an extension whose work
outlives its request, such as a background task.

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
A client that exits mid-request looks the same as one that only closed its
end, so `Run` waits for those answers only as long as
`fastmcp.ShutdownTimeout` allows, as [Shutting down](#shutting-down)
describes, and then ends the contexts of the handlers still running.
These environment variables select HTTP instead:

| Variable | Meaning | Default |
| --- | --- | --- |
| `FASTMCP_TRANSPORT` | `stdio`, `http`, or `streamable-http` | `stdio` |
| `FASTMCP_HOST` | The address HTTP listens on | `127.0.0.1` |
| `FASTMCP_PORT` | The port HTTP listens on | `8000` |
| `FASTMCP_STREAMABLE_HTTP_PATH` | The MCP endpoint | `/mcp` |
| `FASTMCP_HTTP_ALLOWED_HOSTS` | A JSON array of hosts to allow besides the loopback names and the bind host | none |
| `FASTMCP_HTTP_ALLOWED_ORIGINS` | A JSON array of browser origins to allow besides the server's own | none |
| `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION` | `true`, `false`, or `auto`, in any case | `auto` on a loopback bind or with a list; on any other bind, only the `Origin` check |

An empty variable counts as unset. A value that does not parse, such as
`FASTMCP_HTTP_ALLOWED_HOSTS=example.com` without the JSON brackets, is an
error that `Run` returns before it serves anything. The last three
variables are the `Host` and `Origin` checks that [HTTP](#http) describes.

`New` reads one more variable, whatever the transport.
`FASTMCP_MASK_ERROR_DETAILS` turns on `WithMaskErrorDetails` when it is
`1`, `true`, `t`, `yes`, `y`, or `on`, in any case, and leaves it off when
it is `0`, `false`, `f`, `no`, `n`, or `off`. Any other value, the empty
one included, makes `New` panic, as a Python FastMCP server refuses to
start with one, because a masking setting that fails open sends internal
error text to clients. `WithMaskErrorDetails` masks whatever the variable
says. A function given to `WithEnv` cannot tell an empty variable from an
unset one, so with it an empty value counts as unset.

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

Over HTTP, `Run` serves Streamable HTTP at the endpoint path, the
[routes you add](#custom-routes), the [Server Card](server-cards.md), and
an auth provider's routes, and answers 404 Not Found on every other path.
The server is stateless: each request stands alone, with no session to
keep, so any replica can answer any request. The endpoint serves POST
alone. It answers every other method with 405 Method Not Allowed and
`Allow: POST`, before it checks a bearer token, except DELETE, which goes
through the bearer check first, as in Python FastMCP, and then gets the
same 405, because a stateless server has no session to end.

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

The handler checks the `Host` and `Origin` headers, with the rules of
Python FastMCP, so that a web page in a browser cannot reach a local server
through DNS rebinding. A request whose `Host` is not allowed gets 421
Misdirected Request, and one whose `Origin` is not allowed gets 403.

- The names `localhost`, `127.0.0.1`, and `::1`, and the address a
  connection arrived at, are always allowed hosts. A port in the header is
  ignored.
- On a loopback bind, with a list of hosts or origins, or with
  `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION=auto`, the address of each
  connection decides, not the address the server binds. A server bound to
  `0.0.0.0` with `auto` still checks the `Host` of connections that arrive
  on a loopback address, which is how DNS rebinding reaches it. The `Host`
  check runs for those connections and when you give a list of hosts.
- On a non-loopback bind, such as `0.0.0.0`, with no setting at all, `Run`
  checks no `Host` on any connection, as Python FastMCP does, so a proxy or
  a sidecar on the same host that connects over `127.0.0.1` with the public
  `Host` keeps working. Only the `Origin` rule below applies, and `Run` logs
  a warning when it serves this way. Set `auto` or give a list to check the
  `Host` of loopback connections too.
- A browser request from the server's own origin passes, and so does one
  from a loopback origin to a loopback host. Any other origin has to be in
  the list.
- The spec says a server must validate `Origin` on every connection, which
  Python FastMCP does not do on a non-loopback bind. This server does:
  when no origins are listed, a request with an `Origin` header must have
  an Origin whose host and port equal its `Host`, in any case and with a
  missing port read as the scheme's default, and gets 403 otherwise.
  Requests without an `Origin` pass. Only `HostOriginProtection(false)`
  turns this off too.
- The server sees the scheme of its own connection. Behind a proxy that
  terminates TLS, a page at `https://mcp.example.com` sends an `Origin`
  that says `https`, so list your own origin, `AllowedOrigins("https://mcp.example.com")`.

A server bound to `0.0.0.0`, or to any other address that is not loopback,
checks no `Host` until you turn the check on. Any one of these does:

- Set `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION=auto`. `Run` then checks the
  `Host` of each connection that arrives on a loopback address, which is
  where a DNS-rebinding request arrives, and leaves the other connections
  to the `Origin` rule.
- List the names clients use, with `fastmcp.AllowedHosts("mcp.example.com")`
  or `FASTMCP_HTTP_ALLOWED_HOSTS='["mcp.example.com"]'`. `Run` then checks
  the `Host` of every connection.
- Pass `fastmcp.HostOriginProtection(true)`, or set
  `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION=true`, to check every connection.
  Without a list, only the loopback names and the address of the connection
  pass, so list your public names too.

`fastmcp.AllowedHosts` and `fastmcp.AllowedOrigins` add to what is allowed.
Both take patterns, where `*` matches any run of characters, so
`*.example.com` allows every subdomain. An origin pattern without a port
means the scheme's default port, and `http://localhost:*` allows any port.
Giving a list, even an empty one, turns the full checks on.
`fastmcp.HostOriginProtection` turns them on for every request with `true`,
or off with `false`. Off leaves the server open to DNS rebinding, so use it
only behind a proxy that makes the same checks.
`fastmcp.WithHandlerOptions` passes these options to the handler `Run`
builds. A web page at `https://app.example.com`, for example, needs its
origin listed:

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
			fastmcp.WithHandlerOptions(fastmcp.AllowedOrigins("https://app.example.com")))
	}()

	fmt.Println(originStatus("http://"+ln.Addr().String()+"/mcp", "https://app.example.com"))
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

### Custom routes

`s.HandleFunc` and `s.Handle` add an HTTP route beside the MCP endpoint, as
Python FastMCP's `custom_route` does, for a health check, a status page, or
a webhook receiver. Only HTTP serves them.

```go
func ExampleServer_HandleFunc() {
	s := fastmcp.New("bookings")
	s.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost:8000/health", nil))
	fmt.Println(rec.Code, rec.Body)
	// Output: 200 ok
}
```

- A route needs no bearer token, even when the server has an auth
  provider, so a load balancer can reach a health check.
- It gets the endpoint's `Host` and `Origin` checks, so a page in a browser
  on another origin cannot send it requests. `fastmcp.PublicRoute()` lets
  such pages read the route: its GET, HEAD, and OPTIONS requests get Python
  FastMCP's checks alone, and its other methods keep the endpoint's.
- The handler answers every method, so check `r.Method` to refuse one.
- The path is matched exactly and must start with `/`. It is not a
  `http.ServeMux` pattern: a segment that starts with `:` or `*`, or a `{`
  or `}`, makes `HandleFunc` panic, and so does a second route at a path the
  server already has. `/health` and `/health/` are one path.
- `Run` returns an error before it serves when a route has the endpoint's
  path, with or without a trailing slash, the card's, or an auth provider
  route's.
- The routes of a server you [mount](extending.md) come with it. The
  parent's route wins a path both have, as in Python FastMCP.

### Request body limit

The server reads at most 4 MiB of a request body, the limit of go-sdk and
Python FastMCP. `fastmcp.MaxRequestBodyBytes` changes it. The endpoint
answers a larger body with 413 Request Entity Too Large without reading
the rest, and a route's handler that reads past the limit gets an
`*http.MaxBytesError`:

```go
func ExampleMaxRequestBodyBytes() {
	s := fastmcp.New("bookings")
	web := httptest.NewServer(s.Handler(fastmcp.MaxRequestBodyBytes(1024)))
	defer web.Close()

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"padding":"` + strings.Repeat("x", 1024) + `"}}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, web.URL, strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := web.Client().Do(req)
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	fmt.Println(resp.StatusCode)
	// Output: 413
}
```

### Shutting down

When the context ends, `Run` stops accepting requests, ends each open
`subscriptions/listen` stream with its result, and waits for the requests
in progress. `fastmcp.ShutdownTimeout` sets how long it waits; the default
is 30 seconds. Over stdio the wait also starts when the client closes its
end. Requests still running then are cut off, their handlers' contexts
end, and `Run` returns an error that wraps `context.DeadlineExceeded`. `Run` does not return while any handler is
still running, a route's handler included, so once it returns, the program
can close what its handlers use, such as a database. A handler that ignores its context delays `Run`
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
own mux instead of calling `Run`. It applies the same `Host` and `Origin`
checks, and takes the same options, such as `AllowedOrigins`. It decides
whether the checks run from the address each connection arrived at, since
it does not know what the server binds, and it reads none of the
environment variables above. Your
program then owns the listener, TLS, middleware, and shutdown. When the
server has [extensions or providers](extending.md#lifespan) with a
lifespan, call `Start` before your HTTP server starts and `Shutdown` after
it stops. When your `http.Server` begins its `Shutdown`, the handler closes
`fastmcp.Stopping`, so requests that stay open until the server stops,
such as an [event stream](events.md#delivery) or a `subscriptions/listen`,
end, and your server's `Shutdown` does not wait for them:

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

This example's `/healthz` route gets none of the server's checks. The
routes added with `s.HandleFunc`, the card, and an auth provider's routes
come from `s.Routes`, which takes the same options and makes the same
checks as `Run`. Mount it at the root:

```go
func ExampleServer_Routes() {
	s := fastmcp.New("bookings")
	s.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})

	routes, err := s.Routes(fastmcp.MCPPath("/mcp"))
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler(fastmcp.MCPPath("/mcp")))
	mux.Handle("/", routes)
	web := httptest.NewServer(mux)
	defer web.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, web.URL+"/health", nil)
	if err != nil {
		panic(err)
	}
	resp, err := web.Client().Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	fmt.Println(resp.StatusCode, string(body))
	// Output: 200 ok
}
```

## Authorization

`fastmcp.WithAuth` makes a server require a bearer token on HTTP, and
`Run` serves the routes that tell a client where to get one. See
[Authorization](auth.md).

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

## Server identity

`fastmcp.WithTitle`, `fastmcp.WithDescription`, `fastmcp.WithWebsiteURL`,
and `fastmcp.WithIcons` set what clients show about the server, beside its
name and version in the discover result. `WithInstructions` is the text
that tells a model how to use the server; `WithDescription` is the short
line for a person.

```go
func ExampleWithTitle() {
	s := fastmcp.New("orders", fastmcp.WithTitle("Order desk"))
	c := mustConnect(s)
	fmt.Println(c.ServerInfo().Title)
	_ = c.Close()
	// Output: Order desk
}
```

## Manifest

`Server.Manifest` returns a JSON description of the server, the same shape
that `fastmcp inspect --format fastmcp` prints for a Python FastMCP server:
the server's name, instructions, version, website, and icons, then every
tool, prompt, resource, and resource template with its tags, icons,
annotations, `_meta`, and schemas. Use it to review what a server offers,
to diff one release against another, or to compare a server with its Python
twin.

```go
func ExampleServer_Manifest() {
	s := fastmcp.New("orders", fastmcp.WithVersion("1.4.0"))
	fastmcp.AddTool(s, "ship", noop, fastmcp.Tags("fulfilment"))

	manifest, err := s.Manifest(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	var doc struct {
		Server struct{ Name, Version string }
		Tools  []struct {
			Key  string
			Tags []string
		}
	}
	if err := json.Unmarshal(manifest, &doc); err != nil {
		log.Fatal(err)
	}
	fmt.Println(doc.Server.Name, doc.Server.Version)
	fmt.Println(doc.Tools[0].Key, doc.Tools[0].Tags)
	// Output:
	// orders 1.4.0
	// tool:ship@ [fulfilment]
}
```

The manifest lists components as a caller with no token sees them, as
Python's does, so the server's middleware runs, mounted servers and
providers are included, and a component that an [auth check](auth-checks.md)
refuses to an anonymous caller is left out. Skills appear as the resources
that serve them. `Manifest` does not start the server's lifespan and does
not count as serving, so it can run before `AddSkill`.

The output differs from Python's in a few places, because the Go types
carry less than Python's:

- `environment` names this module's version and the Go SDK's.
- A template's `parameters` schema has one required string property for
  each variable.
- The read-only and idempotent hints print `false` only when set with
  `ReadOnlyHint(false)` or `IdempotentHint(false)`, and only for the
  server's own tools, because the SDK's fields cannot tell false from
  unset. The hints follow the listed version through a rename. Replacing
  the annotations also replaces the hints. A resource priority of zero
  prints when set with `SetPriority`.
- Tags are sorted, and components are listed sorted by name or URI.
- `server.capabilities` is the fixed value Python prints, not what this
  server advertises.

A resource or template shows the name that `Name` gives it, which defaults
to its URI.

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
