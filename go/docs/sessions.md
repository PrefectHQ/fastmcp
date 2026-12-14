---
title: Sessions
description: Keep state across requests on stateless MCP connections, per user or per session the client creates, and show each caller its own set of components.
---

MCP 2026-07-28 is stateless: every request stands alone, and the
connection keeps nothing between them. A tool that remembers something
from one call to the next, such as the items in a cart, keeps it in
session state, which the server stores and keys to the caller. This is
Python FastMCP's session state, with the same keys and layout, so a Go
server and a Python server that share a store share their sessions.

There are two kinds: a session per user, and sessions that a client
creates and passes back by ID.

## Per-user state

`fastmcp.UserSession(ctx)` returns the session of the caller, keyed by
its access token's client ID, issuer, and subject. Each user has one, and
nothing has to create it:

```go
fastmcp.AddTool(s, "remember", func(ctx context.Context, a factArgs) (string, error) {
	session, err := fastmcp.UserSession(ctx)
	if err != nil {
		return "", err
	}
	facts, _, err := fastmcp.SessionValue[[]string](ctx, session, "facts")
	if err != nil {
		return "", err
	}
	facts = append(facts, a.Fact)
	if err := session.Set(ctx, "facts", facts); err != nil {
		return "", err
	}
	return fmt.Sprintf("Remembered %d facts.", len(facts)), nil
})
```

Two users of the server each see their own facts:

```go
callAndPrint(alice, "remember", factArgs{"likes tea"})
callAndPrint(alice, "remember", factArgs{"lives in Ohio"})
callAndPrint(bob, "remember", factArgs{"likes coffee"})
```

A request without an access token has no user to key a session on, so
`UserSession` returns `fastmcp.ErrSessionAuth`, which the caller sees even
when the server masks error details. See [Authorization](auth.md).

## Sessions a client creates

When one user needs several buckets, such as separate carts, the client
says which one it means. A tool takes a `fastmcp.SessionID` argument, and
`fastmcp.GetSession` resolves it:

```go
s := fastmcp.New("shop")
s.AddProvider(fastmcp.SessionProvider())
fastmcp.AddTool(s, "add_to_cart", func(ctx context.Context, a cartItem) (string, error) {
	session, err := fastmcp.GetSession(ctx, a.SessionID)
	if err != nil {
		return "", err
	}
	cart, _, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
	if err != nil {
		return "", err
	}
	cart = append(cart, a.Item)
	if err := session.Set(ctx, "cart", cart); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d items in cart.", len(cart)), nil
})
return s
```

`fastmcp.SessionProvider()` serves two tools: `create_session`, which
returns a new session's ID, a random UUID, and `end_session`, which takes
a `session_id` and deletes the session. Without it no ID can be created,
so every `GetSession` fails. A `SessionID` property in a tool's input
schema is a required string whose description tells a model to create a
session and pass its ID back, after any description of your own:

```json
{"additionalProperties":false,"properties":{"item":{"type":"string"},"session_id":{"description":"Session identifier. Use a tool to create a session, then pass the resulting id here to persist state across calls in the same session.","type":"string"}},"required":["session_id","item"],"type":"object"}
```

`GetSession` resolves only an ID that the same caller created and has not
ended. Any other ID, one nobody created or one another user created, gets
`fastmcp.ErrInvalidSession`, whose message is the same in both cases, so a
caller cannot probe for other users' sessions:

```go
id := createSession(c)
callAndPrint(c, "add_to_cart", cartItem{id, "apple"})
callAndPrint(c, "add_to_cart", cartItem{id, "pear"})
callAndPrint(c, "add_to_cart", cartItem{"made-up", "plum"})
```

prints:

```text
1 items in cart.
2 items in cart.
Invalid or unknown session.
```

A tool can create and end sessions itself with `fastmcp.CreateSession`
and `fastmcp.EndSession`. When your application has IDs of its own, such
as conversation IDs, take them as plain string arguments instead.

## The session

Both kinds give a handler a `*fastmcp.SessionState`. Values are JSON:
`Set` stores one, `Get` returns its JSON, and `fastmcp.SessionValue`
decodes it into a Go type. `Delete` removes one value. `Clear` removes
every value and keeps the session, so its ID still resolves; `End` deletes
the session, as `end_session` does. `ID` is the session's ID, and "" for
a user's session.

```go
session := newCart(ctx)
if err := session.Set(ctx, "cart", []string{"apple"}); err != nil {
	return "", err
}
cart, found, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
return fmt.Sprint(cart, found), err
```

A session is stored as one value, so two requests that change one session
at the same moment can lose one change, as in Python.

For a session created with `create_session`, the store checks that the
session is still live as part of each write. If `end_session` or expiry
wins between the read and the write, `Set`, `Delete`, or `Clear` returns
`fastmcp.ErrInvalidSession` and the session stays gone. This guarantee
requires every writer to use conditional updates. Python FastMCP does
not perform this check.

## Isolation

A session is keyed by the caller first and the ID second. The caller is
the token's client ID, issuer, and subject, so the same subject from two
issuers, or one user of two OAuth clients, has two sets of sessions. One
caller cannot reach another's session, whatever ID it passes.

Without authentication every caller is the same one. A session ID is
then a bearer handle: whoever holds it can read and change the session.
IDs are random, so they cannot be guessed, but a leaked ID is a leaked
session. Use authentication when the server has more than one tenant.

## Storage

Sessions live in the server's session store, a memory store of its own
unless `fastmcp.WithSessionStore` gives one. To share sessions between
replicas, or with Python FastMCP servers, give each the same store, such
as a Redis store (see [Storage](storage.md)):

```go
sessions := store.NewMemory()
s := fastmcp.New("shop", fastmcp.WithSessionStore(sessions))
```

The layout is Python FastMCP's: the collection `fastmcp_state`, the key
`session:<hex SHA-256 of the caller>:<ID>`, with `anon` in place of the
hash for a caller without a token, and the value
`{"value": {"_created": <seconds>, "state": {...}}}`. A user's session has
the ID `_user`. The caller is the compact JSON array of the token's client
ID, issuer, and subject, with null for a part it lacks, as Python's
`current_principal` writes it.

Sessions live in the store of the server whose handler uses them, as in
Python. A mounted server keeps its own sessions, in its own store, unless
it was given the same one, so for sessions that every replica can read,
give a mounted server the same store as the server it is mounted on.

## Limits

Python FastMCP keeps sessions until the store removes them, however large
they grow. Go limits them by default, so that a client calling
`create_session` in a loop, or a tool storing whatever it is sent, cannot
make the server hold without limit:

| Option | Default | Limits |
|---|---|---|
| `fastmcp.WithSessionTTL` | 24 hours | how long a session `create_session` made lasts after it was made or last changed; reading it does not extend it |
| `fastmcp.WithMaxSessionSize` | 1 MiB | the bytes one session's stored state takes; a change past it fails |
| `fastmcp.WithMaxCallerSessions` | 100 | the live sessions one caller has, those that have neither ended nor expired; a `create_session` past it fails |
| `fastmcp.WithMaxCallerRules` | 256 | the rules one caller has (see [Rules for one caller](#rules-for-one-caller)); a rule past it fails, so a tool that disables components as a lock must check the error |

Zero turns a limit off, as in Python. A user's session does not expire,
and `end_session` deletes a session at once. Callers without a token are
one caller, so on a server without authentication the session limit is
shared by every client. The server counts a caller's sessions in the
session store, in the collection `fastmcp_session_index`, which Python
does not read. Each create or change reserves a slot while the server
writes the state. Afterward the server starts the index's expiry timer
so the index lasts at least as long as the session. If setting that
timer fails, the index may persist until the next write. A full index
is checked against live sessions, so ended or expired IDs free up slots.
An unreadable index blocks creation and updates until it expires or is
repaired. Existing sessions remain readable and can still be ended.

Use the same limits and lifetime on all replicas. The count is approximate
when replicas write concurrently or when a writer bypasses the index.

```go
s := fastmcp.New("shop", fastmcp.WithMaxSessionSize(64))
```

## Rules for one caller

A handler can enable and disable components for its caller alone, as
Python FastMCP's `ctx.enable_components`, `ctx.disable_components`, and
`ctx.reset_visibility` do. The rules take a `fastmcp.Match`, as
`Server.Enable` and `Server.Disable` do (see
[Visibility and versions](visibility.md)), and apply after the server's
own rules, so they override them:

```go
s := fastmcp.New("app")
fastmcp.AddTool(s, "report", status, fastmcp.Tags("premium"))
fastmcp.AddTool(s, "unlock", func(ctx context.Context, _ struct{}) (string, error) {
	return "unlocked", fastmcp.EnableComponents(ctx, fastmcp.Match{Tags: []string{"premium"}})
})
fastmcp.AddTool(s, "lock", func(ctx context.Context, _ struct{}) (string, error) {
	return "locked", fastmcp.ResetVisibility(ctx)
})
```

Once alice calls `unlock`, she can call `report`; bob still cannot:

```go
callAndPrint(alice, "unlock", nil)
callAndPrint(alice, "report", nil)
callAndPrint(bob, "report", nil)
```

A component disabled for a caller is served to that caller as if it were
not registered, on every path a server-wide `Disable` covers: lists,
calls, reads, gets, completions, `Mcp-Param-*` header checks, and
list-changed notifications. A client listening for list changes as the
caller hears of a rule change when its lists changed; other callers hear
nothing.

The rules are kept for the caller of the request: the token's client ID,
issuer, and subject. Over stdio and in memory, a request without a token
keeps rules that every stdio and in-memory client of the server shares,
as in Python: two in-memory clients of one server see each other's rules.
Any other request without a token, such as one over HTTP or over a
transport a program connects `Server.MCP` to itself, has no caller to
keep rules for, and `EnableComponents` returns an error. Rules are stored
in the session store, as Python stores them, under
`user:<hash>:_visibility_rules` or `process:_visibility_rules`, and expire
a day after the caller last changed them.

A rule identical to one the caller already has replaces it, as does one
that differs only in the order of a list or a repeat in one, and a caller
has at most 256 rules unless `fastmcp.WithMaxCallerRules` says otherwise.
`ResetVisibility` writes no rules without reading the stored ones, as
Python's does.
A request reads its caller's rules once, so a rule a handler adds applies
to the rest of its request. While the caller's rules cannot be read, its
requests fail with an internal error, as in Python, rather than serve what
it disabled.

The rules apply to the server whose handler adds them and to the servers
mounted on it. A mounted server's tool that enables a tag enables it in
that server, not in its siblings.

## Differences from Python FastMCP

- Python injects a session into a `session: UserSession` parameter; Go
  handlers call `fastmcp.UserSession(ctx)`. Python's optional
  `UserSession | None` is a check of `errors.Is(err, fastmcp.ErrSessionAuth)`.
- `ErrSessionAuth`'s message names the Go functions, not Python's
  parameter annotations.
- Python's session type is `Session`; Go's is `SessionState`, because
  `fastmcp.Session` returns the SDK session of a request.
- `create_session` and `end_session` return their text as Go tools that
  return a string do: as text content, without Python's structured
  `{"result": ...}` and output schema.
- Python sends list-changed notifications to the caller after every rule
  change; Go sends them to each listening client whose lists changed.
- Go expires sessions that `create_session` made, and limits the size of a
  session and the number of a caller's sessions and rules, by default;
  Python does none of these. See [Limits](#limits).
