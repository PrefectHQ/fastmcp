---
title: Proxy
description: Serve another MCP server's tools, resources, and prompts through this one, reached by URL, as a program on stdio, or over any transport, with its progress, logs, and requests for input passed through.
---

A proxy is a server that serves another MCP server's tools, resources,
resource templates, and prompts as its own. Use one to put a server that
runs elsewhere, or as a program on stdio, behind your own server's
transport, authorization, and middleware, or to combine several backends
in one gateway. It is Python FastMCP's `create_proxy`, `FastMCPProxy`,
and `ProxyProvider`.

`fastmcp.NewProxy` builds a server whose only components are the
backend's. It takes the server's options after the target:

```go
weather := newWeather()
proxy := fastmcp.NewProxy("weather-proxy", fastmcp.ProxyTransport(weather.InMemory()))
forecastThrough(proxy)
```

`fastmcp.NewProxyProvider` returns the provider that `NewProxy` adds, for
a server with components of its own or with more than one backend. Add it
with `AddProvider`, which takes `WithNamespace` and `WithToolNames`, as
[Extending](extending.md) describes:

```go
gateway := fastmcp.New("gateway")
remote := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(newWeather().InMemory()))
gateway.AddProvider(remote, fastmcp.WithNamespace("weather"))
```

The backend must speak MCP protocol version 2026-07-28. A backend that
negotiates an older version is refused, and the request that needed it
fails.

## Targets

A target says how the proxy reaches its backend.

`fastmcp.ProxyURL` reaches a backend served over Streamable HTTP. The
proxy opens a new connection for each request it forwards, so the
backend sees the headers of the request it answers, and its log messages
and progress go to the client of that request alone:

```go
backend := httptest.NewServer(newWeather().Handler())
defer backend.Close()

proxy := fastmcp.NewProxy("weather-proxy", fastmcp.ProxyURL(backend.URL))
```

`WithBackendHTTPClient` sets the HTTP client, for TLS settings or
timeouts:

```go
target := fastmcp.ProxyURL(backend.URL, fastmcp.WithBackendHTTPClient(backend.Client()))
```

`fastmcp.ProxyCommand` starts a program that speaks MCP on its standard
input and output. The proxy starts it on the first request it forwards,
and every request shares that connection until the server shuts down.
When the program exits, the next request starts it again. While starts
keep failing, the proxy waits longer before each new start, from 100
milliseconds up to 30 seconds. A request that arrives during that wait
fails at once with an error that says when the proxy starts the program
again; it does not wait for the start. Call `Start` and `Shutdown`
around a server you do not serve with `Run`, so the program stops with
it:

```go
proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyCommand(program, args))
ctx := context.Background()
if err = proxy.Start(ctx); err != nil {
	log.Fatal(err)
}
forecastThrough(proxy)
// Shutdown stops the program.
if err = proxy.Shutdown(ctx); err != nil {
	log.Fatal(err)
}
```

`Shutdown` closes the program's input and waits for it to exit; when the
shutdown's context ends first, it kills the program. A program that has
not answered the proxy's discovery within a minute is killed, and the
requests waiting for it fail; `WithCommandStartTimeout` changes that
time. A request whose context ends stops waiting for the start, and the
lock that guards the start is not held while the program starts, so a
program that hangs blocks no other request. When the server starts to
shut down, the requests waiting for a start stop waiting, and the start
is killed, so `Shutdown` does not wait on a program that never answers.

The program gets only the environment variables Python's MCP SDK passes:
`HOME`, `LOGNAME`, `PATH`, `SHELL`, `TERM`, and `USER`, or on Windows
`APPDATA`, `HOMEDRIVE`, `HOMEPATH`, `LOCALAPPDATA`, `PATH`, `PATHEXT`,
`PROCESSOR_ARCHITECTURE`, `SYSTEMDRIVE`, `SYSTEMROOT`, `TEMP`,
`USERNAME`, and `USERPROFILE`. The rest of the server's environment,
which may hold its secrets, does not reach the program.
`WithCommandEnv` adds variables, and panics on an entry that is not
`KEY=value`. `WithCommandDir` sets its working directory:

```go
// The program gets HOME, PATH, and the few others Python's MCP SDK
// passes, and REGION.
commandThrough("region", fastmcp.WithCommandEnv("REGION=eu-west-1"))
```

`fastmcp.ProxyTransport` reaches a backend through any `mcp.Transport`
that accepts more than one `Connect`, such as a server's `InMemory`
transport or the client package's `client.HTTP` with its own bearer token
or OAuth handler. The proxy connects it once for each request:

```go
// Each request connects to the backend again, which an in-memory
// transport allows.
target := fastmcp.ProxyTransport(newWeather().InMemory())
```

## Headers

A `ProxyURL` connection carries the front request's HTTP headers, as
Python FastMCP's proxy forwards them, except those that describe one HTTP
hop or one MCP connection: `Host`, `Content-Length`, `Content-Type`,
`Accept`, `Connection` and the other hop-by-hop headers, `Cookie`,
`Proxy-Authorization`, `Proxy-Authenticate`, `Proxy-Connection`,
`Last-Event-ID`, and every `Mcp-` header.

`Authorization` is forwarded only when the proxy verified no token for the
request, which is Python FastMCP's rule. A proxy without
[authorization](auth.md) passes the caller's token through, and the
backend decides whether to accept it. A proxy with `WithAuth` accepted a
token issued for the proxy itself, and the MCP authorization spec forbids
passing such a token on, so the backend never sees it. To give such a
backend credentials of its own, set them on the target.

`WithBackendHeader` sends a header with every request to the backend, in
place of a front header of the same name. It panics on a header the MCP
transport sets: `Accept`, `Content-Type`, and every `Mcp-` header:

```go
target := fastmcp.ProxyURL(backend.URL, fastmcp.WithBackendHeader("X-Tenant", "acme"))
tenantThrough(fastmcp.NewProxy("proxy", target))
// Output: "acme"
```

`WithoutForwardedHeaders` stops forwarding, so the backend receives only
the headers `WithBackendHeader` sets:

```go
target := fastmcp.ProxyURL(backend.URL, fastmcp.WithoutForwardedHeaders())
```

The headers go only to the backend's origin; a redirect to another
origin does not carry them. go-sdk does not follow a redirect to another
origin at all, where Python's client follows it with every header but
`Authorization`. `ProxyCommand` and `ProxyTransport` forward no headers.

A message from a `ProxyURL` backend may be at most 1 MiB, the size of an
event Python FastMCP's HTTP client accepts: a larger response body, of
any content type and an error response's included, or a larger stream
event fails the request, so a backend cannot make the proxy hold a
response of any size. A successful event stream is limited one event at
a time, since it may run as long as the call.

## What passes through

A call, read, or get passes the backend's result through: its content,
structured content, and `_meta`, less the keys that describe the backend
connection and the backend's server info, so the client sees the proxy's
identity. A tool error stays a tool error with the backend's message. The
front server sets a read's cache hints, as it does for its own resources.

Each request to the backend carries the front request's `_meta`, which
holds its log level and trace context, less the keys that describe the
front connection. It declares to the backend the client capabilities the
front client declared for input requests (elicitation, sampling, and
roots), and no extension.

When the client asks for progress, the proxy sends the backend a progress
token of its own and matches the backend's progress to the request by it.
The backend's log messages go to the client at the level that client
asked for.

When a backend tool, resource, or prompt asks for input, the request for
input goes to the client, and the client's answers go back to the
backend. The backend's `requestState` goes to the client inside a state
the front server seals, as it seals its own handlers' state
([Elicitation](elicitation.md)), bound to the call, its arguments, and
the caller's token, as Python FastMCP's front server seals a proxied
backend's state. The call is the name the client called, with any
namespace, so a state from one proxy does not work on another proxy's
tool of the same name. The backend gets back exactly the state it sent. A
state the front server did not seal, or sealed for another caller or
call, is refused with "Invalid or expired requestState", so a client
cannot send the backend a state of its own, and one caller's state does
not work for another, even though the backend sees every caller of a
proxy that verifies tokens as the same one.

## Lists and the cache

Every list request goes to the backend. To find the component a call,
read, or get names, the provider uses the backend's last lists for 5
minutes, as Python FastMCP does. `WithProxyCacheTTL` changes that time,
and 0 turns the cache off, which suits a backend whose lists change
often; each call then lists the backend's tools twice, once to check the
arguments and once to find the tool:

```go
gateway := fastmcp.New("gateway")
target := fastmcp.ProxyTransport(newWeather().InMemory())
// The backend adds and removes tools often, so every call looks its
// tool up again.
gateway.AddProvider(fastmcp.NewProxyProvider(target, fastmcp.WithProxyCacheTTL(0)))
```

The cache holds one list of each kind, whichever was read last, whoever
asked for it, as in Python. A list read with one caller's headers can
then find a component for another caller, whose own request to the
backend still carries that caller's headers, so the backend decides what
it serves. The proxy reads at most 250 pages of a list, as Python
FastMCP's client does, and at most 10,000 items; a backend that lists
more is refused, and its components are left out.

A `ProxyCommand` connection listens for the backend's list changes. When
the backend's tools, resources, or prompts change, the proxy drops the
cached list and tells the clients of the front server, as Python
FastMCP's proxy forwards the notifications. A `ProxyURL` or
`ProxyTransport` connection ends with its request, before a change could
arrive, so those clients hear of no change, but a list request always
reads the backend. The proxy tells every client of the front server,
including a client that can see none of the changed components, as
Python FastMCP's proxy does; the notification names no component.

A read goes to the backend when it lists a resource at the URI or a
template that matches it. A template this package cannot parse, such as
one with an RFC 6570 operator, matches every URI.

## Errors

Errors follow Python FastMCP's server. A JSON-RPC error from the backend
on a read or a prompt passes through with its code and message, whether
or not the front server masks errors. On a call it becomes a tool error,
which the front server masks with `WithMaskErrorDetails`. The client
sees `Error calling tool 'x'` when masked. Otherwise the message starts
with that text and adds the backend's message. The protocol's
missing-capability error, -32021, passes through on a call too, since
the client must see its code. A backend the proxy cannot reach is the
proxy's own failure, masked on every method.

A list that fails is left out, and the server logs a warning, as for any
provider. A name the backend does not list goes on to the next provider,
and the client sees the usual unknown tool, unknown prompt, or resource
not found when nobody serves it.

## Authorization

Auth checks on the front server apply to the backend's components as to
its own: an `AuthMiddleware` leaves them out of every list and refuses a
call, read, or get of one it denies, as [Auth checks](auth-checks.md)
describes.

## Skills

`WithProxySkills` makes a `ProxyProvider` a source of the backend's
skills, as Python FastMCP's `ProxyProvider(skills=True)` is. Add it with
`AddSkillsProvider`, and `skills/list` and `skills/get` on the front
server include the skills the backend lists:

```go
gateway := fastmcp.New("gateway")
target := fastmcp.ProxyTransport(backend.InMemory())
// AddSkillsProvider puts the backend's skills in skills/list and
// skills/get.
gateway.AddSkillsProvider(fastmcp.NewProxyProvider(target, fastmcp.WithProxySkills()))
```

The provider reads each skill's files from the backend and checks their
sizes and digests against the backend's entry. It leaves out a skill
whose files do not match, or that has more than 512 files or 16 MiB. It
reads at most 1,000 skills and 64 MiB in all, and leaves out the skills
past that.

The provider caches one caller's skill list and files. When the transport,
verified token, or any header eligible for forwarding changes, the provider
asks the backend for the list and reads the files again. This includes
changes to an unverified `Authorization` header or a custom tenant header.
The cache key stores only a digest of these values.

For the same caller, the provider lists skills again after the cache time
and rereads only the files of skills whose entries changed. Even with
`WithProxyCacheTTL(0)`, the provider reuses files when the backend lists
the same entry. If permissions change, the backend should omit the skill
from `skills/list` as well as deny access to the files.

## Background tasks

A proxy's tools do not run as background tasks, as in Python FastMCP,
where every proxied tool's task mode is forbidden. `ProxyProvider`
implements `ForbidsTasks`, so the [tasks extension](tasks.md#providers-that-forbid-tasks)
runs a call of a proxied tool at once, whatever mode `tasks.Tool` gives
it, and does not list the tool as a task. A call that another extension
runs in a detached request fails with a tool error that says so.

## Limits

- Over a `ProxyCommand` connection, log messages carry no request, so the
  proxy sends each one to the latest of the requests it is forwarding.
  They reach the right client only when requests do not overlap. Progress
  is matched by its token, so it always reaches the right client.
- A `ProxyCommand` backend sees every client as one connection, and
  go-sdk's client caches the results the backend marks cacheable for
  that connection.
- The proxy does not forward completions or resource subscriptions, as
  Python FastMCP's proxy does not. Protocol version 2026-07-28 has no
  `ping`, so there is none to forward.
- `NewProxy` reports the backend's instructions on `server/discover` when
  it has none of its own, as Python FastMCP does. Discovery waits at most
  5 seconds for the backend, and answers without its instructions when
  the backend takes longer, fails, or is waiting to start again. A
  program that discovery starts keeps starting for the requests that
  follow. It forwards no other server metadata, and the
  server identity is always the proxy's: Python's `identity="upstream"`
  has no counterpart.
