# Sessions

A session keeps JSON state across requests. Each request still carries its
own credentials. A session doesn't keep a transport connection open.

Use `ctx.user_session()?` for preferences or a single cart per authenticated
user. The server identifies the user by client ID, issuer and subject, so
two issuers can independently assign the same subject. This bucket has no
expiry. Without authentication, resolution returns
`SessionError::SessionAuthError`. Extracting `Option<UserSession>` gives
`None` in that case.

## Give a caller several sessions

Add `SessionProvider` to offer the client `create_session` and `end_session`.
A tool can take a `SessionId` argument to select one of the caller's
sessions. The generated schema tells the model how to obtain the ID.

```rust
use fastmcp::{
    Context, FastMCP,
    sessions::{SessionId, SessionProvider},
    tools::{Tool, ToolError},
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct AddItem {
    session_id: SessionId,
    item: String,
}

fn main() {
    let add = Tool::new("add", |ctx: Context, args: AddItem| async move {
        let cart = ctx.get_session(&args.session_id).await?;
        cart.set(&args.item, json!(true)).await?;
        Ok::<_, ToolError>("added")
    });
    let _server = FastMCP::new("shop")
        .add_provider(SessionProvider, None)
        .tool(add);
}
```

You can also call `ctx.create_session().await?` and
`ctx.end_session(&id).await?` yourself. Unknown, foreign, expired and
ended IDs all give `SessionError::InvalidSession`. Without authentication,
anyone who knows a session ID can use it. Treat it as a secret.

Both kinds of session have `get`, `set`, `delete` and `clear`.
`get` returns `None` for an absent key and `Some(Value::Null)` for JSON
null. `clear` preserves a named session. `end` deletes it.

## Choose a store and limits

Each server starts with a private in-memory [store](storage.md). Use
`FastMCP::session_store` for persistence or for replicas. Servers sharing a
store share their users' state and rules. Keep unrelated servers separate.

| Builder method | Default | Applies to |
| --- | --- | --- |
| `max_session_size` | 1 MiB | Entire serialized state document |
| `max_caller_sessions` | 100 | Live named sessions per caller, one shared quota for anonymous callers |
| `session_ttl` | 24 hours | Named sessions, measured from creation or the latest write |
| `max_caller_rules` | 256 | Visibility rules per caller |

Zero disables each limit. Reads leave the expiry unchanged. Concurrent
edits replace the whole state document, so the last write wins. Serialize
edits in your application if you need to preserve both. An edit cannot
recreate a session that ended or expired before the write. That guarantee
requires all writers to use the store's atomic conditional update. Python
writers don't participate. Session admission and rule changes are serialized
within a server. The quota index keeps the caller's slot until at least the
session's expiry, including time spent writing state. Failed cleanup can
leave stale IDs in the bounded index. The server checks which sessions
are live before refusing a new one at the limit.

Across replicas the count limit is approximate and concurrent rule changes
can replace one another.

## Change what a caller sees

Use `ctx.disable_components(selector).await?` and
`ctx.enable_components(selector).await?` with a [visibility](visibility.md)
selector. Caller rules apply after server rules. The last match decides,
and enabling a component keeps its [authorization checks](auth-checks.md)
in force. Identical rules move to the end without consuming another slot.

Rules belong to the authenticated user across all their sessions.
Unauthenticated stdio and in-memory clients share a process identity.
Anonymous HTTP clients and transports the server cannot identify get
`SessionError::NoCaller` when changing rules.

Rules expire one day after the last change. Each list or call reads one
snapshot per server. A nested request takes a fresh snapshot. Listeners
for that caller hear about changes to their visible lists. If the server
cannot read the rules it refuses the request. Calling
`ctx.reset_visibility().await?` from a trusted context for the affected
caller clears even an unreadable record.
