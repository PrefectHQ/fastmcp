---
title: Protocol
description: FastMCP for Go 0.1.0 speaks MCP 2026-07-28 only; what older clients and older servers see.
---

FastMCP for Go 0.1.0 speaks one revision of the Model Context Protocol:
2026-07-28. The server answers nothing older, and the client connects to
nothing older. Python FastMCP and FastMCP for TypeScript also serve the
2025 revisions; use one of them when you must reach clients that have not
moved to 2026-07-28.

## What 2026-07-28 changes

The 2026-07-28 revision is stateless. A client does not open a session
with an `initialize` handshake. It sends `server/discover` to learn the
server's name, version, instructions, and capabilities, and every later
request stands on its own. That is why any replica of a server can answer
any request, and why FastMCP for Go needs no session store.

A few other parts of the revision show up in this library:

- A call that needs the user's input ends with an input-required result,
  and the client calls again with the answers. [Elicitation](elicitation.md)
  covers how a handler asks.
- A client declares its capabilities with every request, and the server
  must not ask it for input it did not declare. FastMCP refuses such a
  round with the missing-capability error, code -32021;
  `fastmcp.ClientCapabilities` returns what the client declared. See
  [Clients that cannot answer](elicitation.md#clients-that-cannot-answer).
- Results carry `ttlMs` and `cacheScope` hints, which
  `fastmcp.WithCache` sets; see [Running](running.md#caching-and-pagination).
- The revision deprecates server logging, but clients still read log
  notifications, so the server advertises logging and `fastmcp.Logger`
  sends them; see [Context](context.md#logging).
- `ping` is not available under 2026-07-28. To check that a server
  answers, list its tools.

## An older client

A client that speaks only an older revision starts with `initialize`, and
the server refuses it with JSON-RPC error code -32022. Over HTTP, the
response status is 400 Bad Request. The error names the version the client
sent in `params.protocolVersion` as `data.requested` and lists the versions
the server supports in `data.supported`. This helper sends such a request.

```go
// postInitialize sends url the initialize request that a client of
// revision 2025-11-25 opens with, adding header to the request, and returns
// the response status and body.
func postInitialize(url string, header map[string]string) (status, body string) {
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
		`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old-client","version":"1.0.0"}}}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(initialize))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		panic(err)
	}
	return resp.Status, strings.TrimSpace(string(data))
}
```

```go
func ExampleServer_Handler_olderClient() {
	web := httptest.NewServer(fastmcp.New("notes").Handler())
	defer web.Close()

	status, body := postInitialize(web.URL, nil)
	fmt.Println(status)
	fmt.Println(body)
	// Output:
	// 400 Bad Request
	// {"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2026-07-28"],"requested":"2025-11-25"}}}
}
```

Over stdio, the SDK returns the same error code and supported versions,
but leaves `data.requested` empty for a legacy handshake.

An older client may also send `MCP-Protocol-Version` on subsequent HTTP
requests. The server reports that version in `data.requested`. The header
takes precedence over the version in an `initialize` request. The JSON-RPC
response echoes the request ID, or uses `null` when no ID is available.

```go
func ExampleServer_Handler_olderClientHeader() {
	web := httptest.NewServer(fastmcp.New("notes").Handler())
	defer web.Close()

	status, body := postInitialize(web.URL, map[string]string{"MCP-Protocol-Version": "2025-11-25"})
	fmt.Println(status)
	fmt.Println(body)
	// Output:
	// 400 Bad Request
	// {"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2026-07-28"],"requested":"2025-11-25"}}}
}
```

## An older server

The FastMCP for Go client asks for 2026-07-28. The Go SDK under it tries
`server/discover` first, and falls back to `initialize` when the server
answers it with an error. When the server then settles on an older
version, `client.Connect` closes the connection and returns an error that
wraps `client.ErrUnsupportedProtocol`:

```text
unsupported MCP protocol version: the server negotiated 2025-11-25, and this client speaks only 2026-07-28
```

Check for it with `errors.Is(err, client.ErrUnsupportedProtocol)`. See
[Client](client.md) for the rest of the client.
