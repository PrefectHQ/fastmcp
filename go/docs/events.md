---
title: Events
description: Offer event types that clients subscribe to, and deliver each event by poll, by push over an open stream, or by webhook, from your code, an upstream reader, or a background source.
---

The `events` package serves the MCP events extension,
`io.modelcontextprotocol/events` (SEP-3415), as Python FastMCP does. A
server names event types, such as `deploy.finished`, and a client
subscribes to one and gets each event that happens after its cursor. The
package is experimental: the extension is a draft, and this API may
change in any release.

A client can get events three ways:

| Delivery | How it works |
| --- | --- |
| `poll` | The client calls `events/poll` with its cursor, and the result says when to poll next. |
| `push` | The client calls `events/stream`, and the server pushes each event as a notification while the request stays open. |
| `webhook` | The client calls `events/subscribe` with a URL, and the server POSTs each event to it. See [Webhooks](#webhooks). |

The Go client in the `client` package and Python FastMCP's events client
both subscribe to a Go server; see [Client](client.md).

## Event types

`events.New` returns the extension, and `fastmcp.WithExtension`
registers it. `events.Define` adds an event type whose payload is a Go
struct, and `Emit` records an event of that type. A client subscribed to
the type gets it:

```go
ctx := context.Background()
x := events.New()
deploys := events.Define[deployFinished](x, "deploy.finished")
c := connect(x)
defer func() { _ = c.Close() }()

sub, err := c.SubscribeEvents(ctx, "deploy.finished", nil, "")
if err != nil {
	panic(err)
}
defer sub.Close()
if err := deploys.Emit(ctx, deployFinished{Service: "api"}); err != nil {
	panic(err)
}

event := <-sub.Events()
fmt.Println(event.Name, string(event.Data))
```

The payload must encode to a JSON object. Its JSON Schema, built from the
Go type as a tool's is, is the type's `payloadSchema` in `events/list`.
`events.Description` and `events.Meta` set the type's description and
`_meta`. `Emit` gives the event a random ID and the current time unless
`events.WithID` and `events.WithTimestamp` set them, and
`events.WithMeta` gives the event its own `_meta`:

```go
// The ID and timestamp are generated when the options leave them out.
err = deploys.Emit(ctx, deployFinished{Service: "api"},
	events.WithID("deploy-41"),
	events.WithTimestamp(time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)),
)
```

## Subscription arguments

`events.DefineFiltered` adds an event type whose subscriptions take
arguments. The arguments are a Go struct, and its JSON Schema is the
type's `inputSchema`. The server checks each subscription's arguments
against it, then runs the filter on each event, which keeps it or drops
it, and may change it:

```go
// A subscription names the service it wants, and gets only its deploys.
deploys := events.DefineFiltered(x, "deploy.finished", func(_ context.Context, d deployFinished, f serviceFilter) (deployFinished, bool, error) {
	return d, d.Service == f.Service, nil
})
```

The filter's context is the poll's or stream's request, or during webhook
delivery one that carries the subscriber, so `events.Subscriber(ctx)`
returns the caller either way. A filter that serves many tenants from one
event type checks the caller there, since the arguments are whatever the
client sent. Its error fails the poll, and ends a stream or webhook
subscription as a reader's error does (see [Readers](#readers)).

A field tagged `mcpheader` is sent by a Streamable HTTP client in an
`Mcp-Param-*` header too, as for a tool's arguments. The server checks
that each header matches its argument, and that `Mcp-Name` names the
event type, and refuses a request where they differ with HTTP status
400 and error -32020.

## Delivery

By default, every event type offers `poll` and `push`. A poll's result
tells the client to poll again after 30 seconds, or after
`events.WithPollInterval`. `events.WithoutPush` turns streams off, and a
client then polls:

```go
x := events.New(events.WithoutPush())
events.Define[deployFinished](x, "deploy.finished")
c := connect(x)
defer func() { _ = c.Close() }()

types, err := c.ListEvents(ctx)
if err != nil {
	panic(err)
}
fmt.Println(types[0].Delivery)
```

A stream sends `notifications/events/active` with the subscription's
cursor, then `notifications/events/event` for each event. When nothing
is sent for the heartbeat interval that the client asks for, between one
and 60 seconds and 30 by default, it sends
`notifications/events/heartbeat`. It reads at most 500 events at a time,
and sends each one before it reads more. A client that stops reading
fails the server's push timeout (`fastmcp.WithPushTimeout`), which ends
the stream, so a slow client never makes the server buffer events for
it. The client then opens the stream again from its cursor.

A server holds at most 100 open streams per authenticated caller and
10,000 in total, `events.DefaultStreamsPerCaller` and
`events.DefaultMaxStreams`; a stream past either cap is refused with
-32025. `events.WithStreamLimits` sets other caps, and zero or less turns
one off. Callers without a token count only toward the total.

When the server shuts down, each open stream ends with error -32000.
Both the Go and the Python client read that as a lost connection, and
open the stream again from the cursor, on this server or another one.
Under `Handler`, the streams end when your `http.Server` begins its
`Shutdown`; see [Running](running.md#inside-your-own-http-server).

## The log

`Emit` appends each event to a log, and polls and streams read from it.
The default log, `events.NewMemoryLog(events.DefaultBuffer)`, keeps the
newest 1000 events of each type in memory. A cursor names a position in
it. A client whose cursor the log can no longer place, because the
events after it were evicted or the cursor came from another process,
gets the oldest events the log holds and `truncated: true`, which says
it may have missed some.

`events.WithLog` sets the log. Processes that share a log serve the same
events and the same cursors, so a client can poll or stream from any of
them. A custom log implements `events.Log`.

```go
shared := events.NewMemoryLog(events.DefaultBuffer)
first := events.New(events.WithLog(shared))
second := events.New(events.WithLog(shared))
if err := events.Define[deployFinished](first, "deploy.finished").Emit(context.Background(), deployFinished{Service: "api"}); err != nil {
	panic(err)
}
fmt.Println(string(lastRecord(second).Data))
```

### Redis

Use `redis.NewEventLog` from `github.com/prefectlabs/fastmcp-go/store/redis`
to share events across replicas and keep cursors valid across restarts.
Here `goredis` is `github.com/redis/go-redis/v9`. Keep the client open for
the life of the server.

```go
c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
defer func() { _ = c.Close() }()

shared := redis.NewEventLog(c, redis.EventLogOptions{})
x := events.New(events.WithLog(shared))
```

By default the log keeps the last 10,000 events of each type under
`fastmcp-events`. Set `EventLogOptions.Name` to separate applications in
one database and `MaxEvents` to change the limit. Each blocking wait opens
its own Redis connection so that publishers can still use the client pool.

Go and Python FastMCP's `RedisEventLog` use the same stream IDs as cursors
and the same keys on standalone Redis. Replicas with the same name also
share each source's upstream position and lease. Go uses Redis `EVAL` to
check and renew the lease in one operation.

## Readers

An event type whose events live in another system, such as a CI
server's build history, can read them from there instead of the log.
`SetReader` sets a `Reader`, which gets the subscription's cursor and
arguments, and returns a `Batch` of the events after it with the cursor
after them. The cursor is the reader's own, so a client can resume from
any position the upstream knows:

```go
// readUpstream serves deploy.finished from upstream. Its cursors are
// positions in upstream.
func readUpstream(_ context.Context, p events.Poll) (events.Batch[deployFinished], error) {
	from := len(upstream)
	if p.Cursor != "" {
		if _, err := fmt.Sscan(p.Cursor, &from); err != nil {
			return events.Batch[deployFinished]{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "bad cursor"}
		}
	}
	batch := events.Batch[deployFinished]{Cursor: strconv.Itoa(len(upstream))}
	for i, d := range upstream[min(from, len(upstream)):] {
		batch.Events = append(batch.Events, events.Event[deployFinished]{
			ID:        fmt.Sprint("deploy-", from+i+1),
			Timestamp: time.Date(2026, 12, 10, 9, from+i, 0, 0, time.UTC),
			Data:      d,
		})
	}
	return batch, nil
}
```

```go
deploys := events.Define[deployFinished](x, "deploy.finished")
deploys.SetReader(readUpstream)
```

A stream calls the reader again after each poll interval, or after the
batch's `NextPoll`, and at once when the batch's `HasMore` is set. A
reader must return at most the poll's `MaxEvents`, with the cursor after
the last event it returns. The server drops the events of a longer batch
past the maximum and reports a gap, since the reader's cursor is after
all of them.

A reader's error goes to the client: a `*jsonrpc.Error` as it is, and
any other error as -32603 `Internal server error`, or `Internal error` in
a stream's error frame, whatever `fastmcp.WithMaskErrorDetails` says.
Readers, logs, and stores fail with upstream details, such as a
connection string, so the details go only to the extension's logger. An error with code `events.CodeNotFound`, `events.CodeForbidden`,
or `events.CodeUnsupported` ends a stream with
`notifications/events/terminated`, and the client does not retry; any
other error is sent as `notifications/events/error`, and the stream reads
again later. An event type with a reader cannot `Emit`.

## Sources

A source is a function that watches an upstream and emits what it
finds, such as a loop over a CI server's API. `Source` registers one.
The server runs each source while it serves, from `Start` to `Stop`, and
runs it again, after a backoff of one second that doubles up to a
minute, when it returns. The `Feed` it gets holds the position it last
saved with `SavePosition`, so a source that restarts resumes where it
left off:

```go
deploys := events.Define[deployFinished](x, "deploy.finished")
saved := make(chan string)
// The source emits what its upstream reports and saves its position
// after it, so a restart, here or in another process, resumes there.
x.Source("ci", func(ctx context.Context, feed *events.Feed) error {
	found, position := pollUpstream(feed.Position)
	for _, d := range found {
		if err := deploys.Emit(ctx, d); err != nil {
			return err
		}
	}
	if err := feed.SavePosition(ctx, position); err != nil {
		return err
	}
	saved <- feed.Position
	<-ctx.Done()
	return nil
})
```

Processes that share a log run each source in one process at a time,
under a lease the log holds; another process takes the source over when
the lease expires. `events.WithoutSources` stops a server from running
the sources, and `RunSources` runs them in a separate worker process
instead.

## Errors

The extension's errors use these codes, as Python FastMCP does:

| Code | Constant | Meaning |
| --- | --- | --- |
| -32023 | `CodeNotFound` | The event type or subscription does not exist. |
| -32024 | `CodeForbidden` | The client may not subscribe. |
| -32025 | `CodeResourceExhausted` | A limit was reached; try later. |
| -32026 | `CodeUnsupported` | The server does not support the delivery mode or cursor asked for. |
| -32027 | `CodeCallbackEndpointError` | The webhook callback URL failed verification. |

## Webhooks

With webhook delivery, the server POSTs each event to an HTTPS endpoint
the client names, so the client does not have to hold a stream open or
poll. Pass `events.WithWebhooks(events.NewWebhooks(...))` to
`events.New`, and serve the server with an auth provider: a subscription
is keyed by the client that asked for it, and `events/subscribe` answers
-32024 without a token.

A client calls `events/subscribe` with an `https` callback URL and a
`whsec_` secret from `events.NewWebhookSecret`, then calls it again
before `refreshBefore`. The lease lasts between one minute and one hour
unless `WithLeases` sets other bounds. Before the first delivery to a
URL, the server POSTs a signed challenge, and the receiver must echo it
back. Each event then arrives as its own POST, in order, signed under
Standard Webhooks with the `webhook-id`, `webhook-timestamp` and
`webhook-signature` headers. A receiver checks every POST with
`events.VerifyWebhook` before trusting the body. A body with a `type`
member is a control message: `verification`, `gap` (events were lost
before the next one), or `terminated` (the reader refused the
subscriber, and the subscription is gone).

```go
secret := events.NewWebhookSecret()
receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	msg, err := events.VerifyWebhook([]string{secret}, r.Header, body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	switch msg["type"] {
	case "verification":
		_ = json.NewEncoder(w).Encode(map[string]any{"challenge": msg["challenge"]})
	case "gap", "terminated":
		fmt.Println("control message:", msg["type"])
	default:
		fmt.Println("received", msg["name"], msg["data"])
	}
}))
defer receiver.Close()

// The server offers webhook delivery to authenticated clients. This
// receiver listens on loopback with a test certificate, so the example
// allows private addresses and trusts that certificate; a real
// receiver is public, and neither option is needed.
transport, _ := receiver.Client().Transport.(*http.Transport)
x := events.New(events.WithWebhooks(events.NewWebhooks(
	events.WithPrivateAddresses(),
	events.WithWebhookTLS(transport.TLSClientConfig),
	events.WithoutSender(),
)))
deploys := events.Define[deployFinished](x, "deploy.finished")
verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"ci-token": {ClientID: "ci-bot"}}}
server := fastmcp.New("ci", fastmcp.WithExtension(x), fastmcp.WithAuth(verifier))
endpoint := httptest.NewServer(server.Handler())
defer endpoint.Close()

// A client subscribes with its callback URL and secret.
subscribeWebhook(endpoint.URL, "ci-token", receiver.URL+"/hooks", secret)

// The sender usually runs with the server and wakes on every emit;
// WithoutSender leaves it to DeliverWebhooks.
_ = deploys.Emit(ctx, deployFinished{Service: "api"})
if err := x.DeliverWebhooks(ctx); err != nil {
	fmt.Println(err)
}
```

The sender runs with the server's lifespan. An emit wakes it at once,
and otherwise it makes a pass every five seconds (`WithSendInterval`). A
failed POST is retried with backoff: the first retry comes after the
send interval, each later wait doubles, and no wait exceeds two minutes.
After ten minutes (`WithRetryWindow`) the event is given up. An answer
of 410 or 413 gives the event up at once. Each event keeps the same
`webhook-id` on every retry and from every replica, so a receiver can
drop repeats.

Delivery refuses any callback host that resolves to a loopback, private,
link-local, or other non-public address, unless `WithPrivateAddresses`
is set. It connects only to the address it checked, uses no proxy, and
follows no redirects. `WithMaxSubscriptionsPerClient` (default 100) caps
each client's live subscriptions, and `WithMaxVerificationsPerHost`
(default 30 per minute) caps the challenges sent to one host. Over
either limit, a subscribe gets -32025. A limit of zero or less means no
limit.

The sender delivers to each subscription on its own, at most one
delivery at a time, and reads the subscription's events from the log as
it goes, so nothing queues up for a slow receiver. It sends to at most 64
subscriptions at once, and to at most 4 of one client's, so one client's
slow receivers cannot hold up the others' deliveries.

Subscriptions, delivery progress, and sending turns live in a
`store.Store`, under the same collection and keys Python FastMCP uses.
Replicas that share one store through `WithWebhookStore` can each answer
a refresh and send. On a host where no process lives long enough to run
the sender, set `WithoutSender` and call `Extension.DeliverWebhooks` on a
schedule.

During a delivery, a reader can call `events.Subscriber(ctx)` to get the
identity from the subscriber's latest subscribe: client ID, scopes,
claims, and expiry, with an empty `Token`. Inside a request, it returns
`fastmcp.AccessToken(ctx)`.

## Differences from Python FastMCP

The wire protocol, the error codes, and the webhook signatures,
subscription IDs, and store keys match Python FastMCP's `fastmcp-events`.
These behaviors differ:

- Every error that is not a `*jsonrpc.Error` reaches the client masked,
  as in Python, and so does a store error from `events/subscribe` or
  `events/unsubscribe`. The detail goes to the extension's logger.
- A filter is a function given to `DefineFiltered`, not a
  `for_subscription` method on the payload's model. It gets the context
  and may return an error, as `for_subscription` may call
  `get_access_token()` and raise.
- Python's server has no cap on open streams; this one has the caps in
  [Delivery](#delivery), and it caps a reader's batch at the poll's
  maximum.
- `events/list` returns every event type in one page.
- A webhook POST opens its own connection, with no reuse across POSTs,
  and reads at most 64 KiB of the receiver's answer.
- Delivery refuses multicast and `fec0::/10` callback addresses too,
  which Python's `is_global` check allows.
- `VerifyWebhook` skips a secret in its list that is not a valid
  `whsec_` secret, where Python raises, and refuses a timestamp that is
  not a plain decimal integer, such as `" 12"` or `1_000`.
- A reader's event timestamps are converted to UTC before they are
  written, where Python keeps the offset the reader gave. Replicas of
  both languages that share one store can then give a reader's event
  without an ID two different webhook IDs.
- When the sender stops in the middle of a POST, the delivery is
  recorded as a timeout failure; Python's cancellation records nothing.
- A limit of zero or less means no limit, where Python's `None` does;
  in Python, zero refuses everything.
- A callback URL that Go's `url.Parse` refuses, such as one with a
  space in its host, is refused, though Python's `urlsplit` accepts some
  of them.
- The -32026 message quotes the event name in single quotes, where
  Python's `repr` switches to double quotes for a name that contains
  one.
- A subscription ID hashes the arguments as the client sent them, before
  defaults are filled in, as Python's does.
