---
title: Elicitation
description: Ask the user for input in the middle of a tool call, and keep values between rounds.
---

Some operations should not finish without a person's say-so. A deploy to
production, a refund, or a bulk delete needs a confirmation, and a sign-up
may need an address the model does not have. Elicitation lets a tool stop,
ask the user a question through the client, and carry on with the answer.

## How a call asks for input

MCP 2026-07-28 has no open connection that the server can push a question
down. A tool that needs input ends the current round instead: the server
answers the call with an input-required result that holds the questions
and a sealed `requestState`. The client asks the user, then calls again
with the same arguments, the answers, and the `requestState`. The server
runs the tool again from the top, and this time the answers are there.

That has one consequence for how you write tools: **code before the
question runs once per round.** Keep it free of side effects, or store what
it computed with `ctx.set_request_state` so the next round can skip it. The
section [Keeping values between rounds](#keeping-values-between-rounds)
shows how.

In fastmcp-rs 0.1.0, only tools can ask for input. `ctx.elicit` in a
resource or prompt handler returns the error `elicitation is only available
in tools`.

## Asking with elicit

`ctx.elicit::<T>(key, message)` asks the client to fill in a form whose
fields are those of the struct `T`. The form's schema comes from `T` the
same way a tool's input schema comes from its arguments: derive
`Deserialize` and `JsonSchema`, and a doc comment on a field describes it
to the user. The protocol allows only flat forms, so every field of `T`
must be a string, a number, a boolean, or an enum of strings. An enum of
strings is an enum whose variants carry no data, such as
`enum Shelf { Top, Bottom }`, and serde's renaming applies to it. An
`Option` field is optional in the form.

A field of any other type, such as a nested struct, fails the call when
the handler reaches `elicit`. The client gets an unexpected tool error that
names `T` and the field, and the server logs it at `warn`:

```text
shop::Order cannot be an elicitation form: its field `address` is not one of the strings, numbers, booleans, or enums of strings that a form accepts
```

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitRequestParams, ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct DeployApproval {
    /// Deploy now.
    approve: bool,
    /// Why, for the audit log.
    #[serde(default)]
    reason: String,
}

/// Deploy a service to production, after the user approves.
#[tool(destructive)]
fn deploy(ctx: Context, service: String) -> Result<String, ToolError> {
    let message = format!("Deploy {service} to production?");
    match ctx.elicit::<DeployApproval>("approval", message)? {
        Elicitation::Accept(DeployApproval { approve: true, reason }) => {
            Ok(format!("deployed {service} ({reason})"))
        }
        _ => Ok(format!("did not deploy {service}")),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("deployer").tools(tools![deploy]);
    let client = Client::builder()
        .on_elicitation(|request| async move {
            if let ElicitRequestParams::FormElicitationParams { message, .. } = &request {
                assert_eq!(message, "Deploy checkout to production?");
            }
            ElicitResult::new(ElicitationAction::Accept)
                .with_content(json!({ "approve": true, "reason": "hotfix" }))
        })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("deploy", json!({ "service": "checkout" })).await?;

    assert_eq!(result.text(), Some("deployed checkout (hotfix)"));
    client.close().await?;
    Ok(())
}
```

The first argument is a key that names the question within this tool, so
two questions in one tool need two keys. The second is the message the
user sees.

The first time the tool reaches `elicit`, `elicit` returns an error. Return
it with `?`: it ends the round with the request for input. When the client
calls again with the answer, the tool runs from the top, and `elicit`
returns the answer instead. The error is a `ToolError`, so the tool's
return type must be `Result<_, ToolError>`, and
`FastMCP::mask_error_details` never hides it.

The fastmcp-rs client answers with the handler you give to
`Client::builder().on_elicitation(..)`, and calls the tool again for you,
so `call_tool` returns the final result. The handler receives rmcp's
`ElicitRequestParams` and returns an `ElicitResult`; both are in
`fastmcp::protocol`.

## The answer

`elicit` returns an `Elicitation<T>`:

- `Elicitation::Accept(value)`: the user submitted the form, and `value` is
  what they entered.
- `Elicitation::Decline`: the user refused to answer.
- `Elicitation::Cancel`: the user dismissed the form without choosing.

A `match` makes the tool handle each case:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

/// Roll a service back to its previous release.
#[tool(destructive)]
fn rollback(ctx: Context, service: String) -> Result<String, ToolError> {
    Ok(match ctx.elicit::<Confirm>("confirm", format!("Roll back {service}?"))? {
        Elicitation::Accept(Confirm { confirmed: true }) => format!("rolled back {service}"),
        Elicitation::Accept(Confirm { confirmed: false }) => "not confirmed".to_owned(),
        Elicitation::Decline => "declined".to_owned(),
        Elicitation::Cancel => "cancelled".to_owned(),
    })
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("deployer").tools(tools![rollback]);
    let client = Client::builder()
        .on_elicitation(|_| async { ElicitResult::new(ElicitationAction::Cancel) })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("rollback", json!({ "service": "checkout" })).await?;

    assert_eq!(result.text(), Some("cancelled"));
    client.close().await?;
    Ok(())
}
```

When the client accepts with a form that does not match `T`, `elicit`
returns a tool error that starts with `the client's answer does not match
the form:`, so the client sees what was wrong. A field with
`#[serde(default)]` gets its default when the form leaves it out.

## Clients that cannot answer

A client declares the elicitation capability with each request when it can
show the user a form. The fastmcp-rs client declares it only when you gave
it an elicitation handler. The server does not send a question to a client
that did not declare the capability. The call fails instead with the
protocol's missing-capability error: JSON-RPC code -32021, with
`{"requiredCapabilities": {"elicitation": {}}}` in its data. Over HTTP the
response status is 400.

The server also checks the mode. A form-mode question needs `form` in the
client's `elicitation` capability, or an empty `elicitation` object, which
the spec treats as form mode. A URL-mode request, which you build yourself
with `InputRequired::new`, needs `url`. A client that lacks the mode gets
the same -32021 error, with `{"elicitation": {"url": {}}}` or
`{"elicitation": {"form": {}}}` in `requiredCapabilities`. The fastmcp-rs
client declares an empty `elicitation` object, so it answers form mode only.

```rust
use fastmcp::{
    Context, FastMCP,
    client::{Client, ClientError},
    elicitation::Elicitation,
    tool, tools,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

/// Delete a user's account after the user confirms.
#[tool(destructive)]
fn delete_account(ctx: Context, user: String) -> Result<String, ToolError> {
    match ctx.elicit::<Confirm>("confirm", format!("Delete {user}?"))? {
        Elicitation::Accept(Confirm { confirmed: true }) => Ok(format!("deleted {user}")),
        _ => Ok("nothing deleted".to_owned()),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("accounts").tools(tools![delete_account])).await?;

    let error = client
        .call_tool("delete_account", json!({ "user": "ada" }))
        .await
        .unwrap_err();

    let ClientError::Protocol(error) = error else {
        panic!("expected a protocol error, got {error}");
    };
    assert_eq!(error.code(), -32021);
    assert_eq!(
        error.data(),
        Some(&json!({ "requiredCapabilities": { "elicitation": {} } }))
    );
    client.close().await?;
    Ok(())
}
```

A tool that can do without the answer checks first.
`ctx.client_capabilities()` returns the capabilities the client declared
with this request, a `fastmcp::protocol::ClientCapabilities` that is empty
when the client declared none:

```rust
use fastmcp::{
    Context, FastMCP, client::Client, elicitation::Elicitation, tool, tools, tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

/// Archive old invoices, asking first when the client can ask the user.
#[tool]
fn archive_invoices(ctx: Context) -> Result<String, ToolError> {
    if ctx.client_capabilities().elicitation.is_none() {
        return Ok("archived nothing: run this from a client that can ask me first".to_owned());
    }
    match ctx.elicit::<Confirm>("confirm", "Archive invoices older than a year?")? {
        Elicitation::Accept(Confirm { confirmed: true }) => Ok("archived".to_owned()),
        _ => Ok("archived nothing".to_owned()),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("billing").tools(tools![archive_invoices])).await?;

    let result = client.call_tool("archive_invoices", json!({})).await?;

    assert_eq!(
        result.text(),
        Some("archived nothing: run this from a client that can ask me first")
    );
    client.close().await?;
    Ok(())
}
```

## Asking for other input

`elicit` builds an elicitation request for you. To ask for anything else
the protocol allows, such as a sampling result, build the request from the
types in `fastmcp::protocol` and return
`ToolError::input_required(InputRequired::new([(key, request)]))`. The
same capability check applies: a sampling request to a client that did not
declare `sampling` fails the call with -32021 naming `sampling`. In 0.1.0
a handler has no way to read the answer to such a request, so keep what it
needs with `ctx.set_request_state` and finish on the next round. MCP
2026-07-28 deprecates sampling and roots (SEP-2577), so code that names
their types needs `#[expect(deprecated, reason = "...")]`:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::InputRequired,
    protocol::InputRequest,
    tool, tools,
    tools::ToolError,
};
use serde_json::json;

#[expect(deprecated, reason = "2026-07-28 deprecates sampling")]
fn greeting() -> InputRequest {
    use fastmcp::protocol::{CreateMessageRequest, CreateMessageRequestParams, SamplingMessage};
    let messages = vec![SamplingMessage::user_text("Write a short greeting")];
    InputRequest::CreateMessage(CreateMessageRequest::new(CreateMessageRequestParams::new(messages, 50)))
}

/// Greet the user, with the client's model when the client offers one.
#[tool]
fn greet(ctx: Context) -> Result<String, ToolError> {
    if ctx.request_state::<bool>().is_some() || ctx.client_capabilities().sampling.is_none() {
        return Ok("Hello!".to_owned());
    }
    ctx.set_request_state(&true)?;
    Err(ToolError::input_required(InputRequired::new([("greeting".to_owned(), greeting())])))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("greeter").tools(tools![greet])).await?;

    let result = client.call_tool("greet", json!({})).await?;

    assert_eq!(result.text(), Some("Hello!"));
    client.close().await?;
    Ok(())
}
```

## Keeping values between rounds

Because the tool runs from the top in every round, anything it computes
before a question is computed again. `ctx.set_request_state(&value)` stores
a value for the next round, and `ctx.request_state::<T>()` reads it back,
deserialized as `T`, or `None` when there is none. A tool keeps one value,
so put several in a struct. This tool scans for duplicates once, even
though it runs twice:

```rust
use std::sync::atomic::{AtomicU32, Ordering};

use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

static SCANS: AtomicU32 = AtomicU32::new(0);

fn scan_for_duplicates() -> u32 {
    SCANS.fetch_add(1, Ordering::Relaxed);
    4
}

#[derive(Deserialize, JsonSchema)]
struct MergeApproval {
    /// Merge the duplicate contacts.
    merge: bool,
}

/// Find duplicate contacts and merge them, after the user approves.
#[tool]
fn merge_duplicates(ctx: Context) -> Result<String, ToolError> {
    let found = match ctx.request_state::<u32>() {
        Some(found) => found,
        None => {
            let found = scan_for_duplicates();
            ctx.set_request_state(&found)?;
            found
        }
    };
    match ctx.elicit::<MergeApproval>("merge", format!("Merge {found} duplicates?"))? {
        Elicitation::Accept(MergeApproval { merge: true }) => Ok(format!("merged {found} duplicates")),
        _ => Ok("merged nothing".to_owned()),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("contacts").tools(tools![merge_duplicates]);
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "merge": true }))
        })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("merge_duplicates", json!({})).await?;

    assert_eq!(result.text(), Some("merged 4 duplicates"));
    assert_eq!(SCANS.load(Ordering::Relaxed), 1);
    client.close().await?;
    Ok(())
}
```

A value set in one round is there in every later round of the same call,
and the answers to earlier questions are too. This tool asks two
questions, so it runs three times, and it counts the rounds in its state:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitRequestParams, ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct ContactName {
    name: String,
}

fn name(answer: Elicitation<ContactName>) -> String {
    match answer {
        Elicitation::Accept(ContactName { name }) => name,
        _ => String::new(),
    }
}

/// Add a contact, asking the user for each part of the name.
#[tool]
fn add_contact(ctx: Context) -> Result<String, ToolError> {
    let round = ctx.request_state::<u32>().unwrap_or(0) + 1;
    ctx.set_request_state(&round)?;
    let first = name(ctx.elicit("first", "First name?")?);
    let last = name(ctx.elicit("last", "Last name?")?);
    Ok(format!("added {first} {last} in round {round}"))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("contacts").tools(tools![add_contact]);
    let client = Client::builder()
        .on_elicitation(|request| async move {
            let answer = match &request {
                ElicitRequestParams::FormElicitationParams { message, .. } if message == "First name?" => "Ada",
                _ => "Lovelace",
            };
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "name": answer }))
        })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("add_contact", json!({})).await?;

    assert_eq!(result.text(), Some("added Ada Lovelace in round 3"));
    client.close().await?;
    Ok(())
}
```

State lasts only as long as the call. A value set in a round that ends any
other way, with a result or an error, is dropped. `set_request_state`
returns an error when the value does not serialize to JSON, and
`request_state` returns `None` when the stored value does not deserialize
as `T`.

The fastmcp-rs client answers at most 10 rounds of one call. A tool that
asks a new question on every round fails on the client with
`ClientError::Connect` and the message `input_required did not complete
within 10 MRTR rounds`.

## Asking the client to call again

A tool can end a round without a question, to make the client call again
later with the state it stored, for example while a job it started is
still running. Return `ToolError::input_required(InputRequired::default())`
after `ctx.set_request_state`. The round ends with only the sealed state,
and the fastmcp-rs client waits before it calls again: 50 milliseconds
after the first such round, doubling up to 250 milliseconds. These rounds
count toward the same limit of 10.

## Sealed request state

The answers so far and the value from `set_request_state` travel to the
client in `requestState`, and the client sends them back. The client is not
trusted with them: the server signs the state with HMAC-SHA256 and binds
it to the call it belongs to. A retry is refused when its state was sealed
for a different tool or different arguments, by a server with a different
name, or when the state is older than its time to live. The client gets
one error for all of these, a JSON-RPC invalid-params error with the
message `Invalid or expired requestState`.

Sealing signs the state and does not encrypt it, so a client can read what
you store. Keep secrets out of `set_request_state`.

The state is not bound to the caller. fastmcp-rs 0.1.0 has no
authentication, so it has no principal to bind to, unlike the Python MCP
SDK, which binds state to the authenticated user. Behind middleware that
authenticates users, one user who obtains another's `requestState` can
replay it for the same tool and arguments until it expires, and the call
continues with the other user's answers and stored value. When that
matters, keep the time to live short, and have the tool check that the
authenticated user may act on its arguments, as it would without
elicitation.

The server reads an answer whether or not it asked for it in an earlier
round, as SEP-2322 says a server should ignore what it does not
recognize: `elicit` reads only the key it is given, and a client that
answers before it is asked could as well answer when asked. An answer that
an earlier round sealed wins over a later answer under the same key, so a
retry cannot change an answer the tool already acted on. An answer that
is not a JSON object, as every kind of answer is, gets a JSON-RPC
invalid-params error.

Four things control sealing:

- `FastMCP::request_state_key(key)` sets the key, which must be at least 32
  bytes. Every replica behind one URL needs the same key, because a retry
  can reach any of them.
- Without that call, the server reads the key from the environment
  variable `FASTMCP_REQUEST_STATE_KEY`. An empty variable counts as unset.
- Without either, each process uses a random key, so state sealed by one
  process does not open in another. A server that serves HTTP logs a
  warning with `tracing` when it starts with a random key.
- `FastMCP::request_state_keys(current, previous)` rotates the key: the
  server seals with `current`, and still opens state that one of the
  `previous` keys sealed. Rotation is set in code only; there is no
  environment variable for previous keys.

`FastMCP::request_state_ttl(duration)` sets how long state stays valid. The
default is 10 minutes.

A key shorter than 32 bytes is not checked until the server starts. Then
`run`, `serve_io`, and the other ways to serve a server return
`Error::RequestStateKey`:

```rust
use fastmcp::{Error, FastMCP};

#[tokio::main]
async fn main() {
    let mcp = FastMCP::new("deployer").request_state_key("too short");

    let error = mcp.serve_io(tokio::io::empty(), tokio::io::sink()).await.unwrap_err();

    assert!(matches!(error, Error::RequestStateKey(_)));
}
```
