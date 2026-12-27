---
title: Elicitation
description: Ask the user for input in the middle of a tool call, resource read, or prompt, and keep values between rounds.
---

Some operations should not finish without a person's say-so. A deploy to
production, a refund, or a bulk delete needs a confirmation, and a sign-up
may need an address the model does not have. Elicitation lets a tool, a
resource, or a prompt stop, ask the user a question through the client, and
carry on with the answer.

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

Tools, resources, resource templates, and prompts can all ask for input,
with the same methods. The examples on this page use tools, and
[Asking from a prompt or a resource](#asking-from-a-prompt-or-a-resource)
shows the other two.

## Asking with elicit

`ctx.elicit::<T>(key, message)` asks the client to fill in a form whose
fields are those of the struct `T`. The form's schema comes from `T` the
same way a tool's input schema comes from its arguments: derive
`Deserialize` and `JsonSchema`, and a doc comment on a field describes it
to the user. The protocol allows only flat forms, so every field of `T`
must be a string, a number, a boolean, an enum of strings, or a `Vec` of an
enum of strings, which makes a multi-select list. An enum of strings is an
enum whose variants carry no data, such as `enum Shelf { Top, Bottom }`,
and serde's renaming applies to it. An `Option` field is optional in the
form.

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

The fastmcp-sdk client answers with the handler you give to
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

`elicit` checks the answer before the handler sees it. An answer that
breaks the form, such as a value outside an enum, a string of the wrong
length, or a number outside its range, is a tool error that starts with
`the client's answer breaks the form:` and names the field. An answer that
passes the form but that `T` cannot read is a tool error that starts with
`the client's answer does not match the form:`. Either way the client sees
what was wrong. A field with `#[serde(default)]` gets its default when the
form leaves it out.

## Titles, choices, and limits

What schemars writes for a field shapes the form. These attributes cover
what a form can say:

- `#[schemars(title = "Low priority")]` on each variant of an enum gives
  the user a name for each choice, as a titled enum. Give a title to every
  variant: schemars lists the variants that have none before the ones that
  do, and a variant with none shows its value.
- A `Vec` of such an enum is a multi-select list.
  `#[schemars(length(min = 1, max = 2))]` limits how many items.
- `#[schemars(length(min = 3, max = 80))]` limits the length of a string,
  and `#[schemars(range(min = 1, max = 5))]` the range of a number.
- `#[schemars(email)]`, `#[schemars(url)]`, and
  `#[schemars(extend("format" = "date"))]` set a string's format.

The server checks the answer against these limits, so a handler never
sees a value outside the set or outside a range. It checks a string's
format too: an `email` has one `@` with text on both sides, a `uri` has a
scheme and something after it, a `date` is a real day as `YYYY-MM-DD`, and
a `date-time` is an RFC 3339 timestamp with an offset. The checks are
structural. A `uri` answer can have any scheme, `javascript:` included, so
a handler that renders one as a link checks the scheme itself. The server
also checks the form
when `elicit` builds it, because a client rejects a form the protocol does
not allow. A field with a `format` other than `email`, `uri`, `date`, or
`date-time`, or with a minimum above its maximum, fails the call with an
unexpected tool error that names the field, instead of failing at the
client.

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

#[derive(Debug, Deserialize, JsonSchema)]
enum Priority {
    #[schemars(title = "Low priority")]
    Low,
    #[schemars(title = "High priority")]
    High,
}

#[derive(Deserialize, JsonSchema)]
struct Ticket {
    #[schemars(length(min = 3, max = 80))]
    title: String,
    #[schemars(email)]
    contact: String,
    priority: Priority,
    #[schemars(length(min = 1))]
    areas: Vec<Priority>,
    #[schemars(range(min = 1, max = 5))]
    severity: Option<u8>,
}

/// File a support ticket from what the user fills in.
#[tool]
fn file_ticket(ctx: Context) -> Result<String, ToolError> {
    Ok(match ctx.elicit::<Ticket>("ticket", "Describe the problem")? {
        Elicitation::Accept(t) => format!("{} ({:?}) from {}", t.title, t.priority, t.contact),
        Elicitation::Decline | Elicitation::Cancel => "no ticket".to_owned(),
    })
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("support").tools(tools![file_ticket]);
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({
                "title": "Login fails",
                "contact": "ada@example.com",
                "priority": "High",
                "areas": ["Low", "High"],
            }))
        })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("file_ticket", json!({})).await?;

    assert_eq!(result.text(), Some("Login fails (High) from ada@example.com"));
    client.close().await?;
    Ok(())
}
```

## Asking for one value

A form with one field does not need a struct. `ctx.elicit_value::<V>(key,
message)` asks for a single `bool`, `String`, number, or enum, in a form
with one field named `value`. With `bool` it is a confirmation:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use serde_json::json;

/// Drop the users table, after the user confirms.
#[tool(destructive)]
fn drop_table(ctx: Context) -> Result<String, ToolError> {
    Ok(match ctx.elicit_value::<bool>("sure", "Drop the users table?")? {
        Elicitation::Accept(true) => "dropped the table".to_owned(),
        _ => "kept the table".to_owned(),
    })
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("admin").tools(tools![drop_table]);
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "value": true }))
        })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("drop_table", json!({})).await?;

    assert_eq!(result.text(), Some("dropped the table"));
    client.close().await?;
    Ok(())
}
```

`ctx.elicit_choice` and `ctx.elicit_choices` ask the user to pick from a
list that you build at run time. A `Choice` has a value, which the handler
gets back, and a title, which the user sees: `Choice::new("dev")` shows its
value, and `Choice::titled("stg", "Staging")` shows its title.
`elicit_choice` returns the one value picked, and `elicit_choices` returns
a `Vec` of the values picked, which can be empty. Both return a tool error
when the list is empty, has an empty value, or repeats a value, and the
server checks that the answer is one of the values.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::{Choice, Elicitation},
    protocol::{ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use serde_json::json;

/// Deploy to an environment the user picks.
#[tool]
fn deploy_to(ctx: Context) -> Result<String, ToolError> {
    let environments = [
        Choice::titled("dev", "Development"),
        Choice::titled("stg", "Staging"),
        Choice::titled("prd", "Production"),
    ];
    Ok(match ctx.elicit_choice("env", "Where should it go?", environments)? {
        Elicitation::Accept(env) => format!("deploying to {env}"),
        Elicitation::Decline | Elicitation::Cancel => "not deploying".to_owned(),
    })
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("deployer").tools(tools![deploy_to]);
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "value": "stg" }))
        })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("deploy_to", json!({})).await?;

    assert_eq!(result.text(), Some("deploying to stg"));
    client.close().await?;
    Ok(())
}
```

## Sending the user to a URL

Some answers should never pass through the client or the model: a sign-in
with a third party, a payment, an API key. `ctx.elicit_url(key, message,
url)` asks the client to send the user to a URL instead of showing a form.
The user's data goes to that page, and the handler learns only what the
user chose to do. `Elicitation::Accept` means the user agreed to open the
URL, which does not mean they finished what the page asks, `Decline` means
they refused, and `Cancel` that they dismissed the request. There is no
value.

The client must have declared `elicitation.url`, which the fastmcp-sdk
client does when it has an `on_url_elicitation` handler, or the call fails
with the missing-capability error. `elicit_url` returns a tool error when
the URL is not an absolute `http` or `https` URL that parses, or has a
user name or password, because the protocol forbids credentials in the
URL. A bad port, an unclosed IPv6 address, whitespace, and a backslash are
refused too, because parsers and clients read them differently.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use serde_json::json;

/// Connect the user's calendar.
#[tool]
fn connect_calendar(ctx: Context) -> Result<String, ToolError> {
    let consent = "https://calendar.example.com/consent";
    Ok(match ctx.elicit_url("consent", "Connect your calendar to continue.", consent)? {
        Elicitation::Accept(()) => "waiting for the calendar".to_owned(),
        Elicitation::Decline | Elicitation::Cancel => "calendar not connected".to_owned(),
    })
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("calendar").tools(tools![connect_calendar]);
    let client = Client::builder()
        .on_url_elicitation(|_| async { ElicitResult::new(ElicitationAction::Accept) })
        .connect(&mcp)
        .await?;

    let result = client.call_tool("connect_calendar", json!({})).await?;

    assert_eq!(result.text(), Some("waiting for the calendar"));
    client.close().await?;
    Ok(())
}
```

MCP 2026-07-28 removed the `elicitationId` field of a URL request, along
with the notification that said the user had finished. rmcp's request type
still has the field, so fastmcp-sdk sends it as an empty string. A handler
that needs to know whether the user finished, across rounds, keeps its own
identifier with `ctx.set_request_state`.

## Asking from a prompt or a resource

A prompt or a resource asks with the same methods, and the call ends the
same way. The error type of a prompt or resource handler converts from the
tool error that `elicit` returns, so `?` works. A client reads the prompt
or the resource again with the answers, and the handler runs from the top.
A prompt asks before it renders its messages:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    prompts::{Arguments, Prompt, PromptError},
    protocol::{ElicitResult, ElicitationAction},
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct Audience {
    /// Who will read the summary.
    reader: String,
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let summarize = Prompt::new("summarize", |ctx: Context, _: Arguments| async move {
        let reader = match ctx.elicit::<Audience>("audience", "Who is this for?")? {
            Elicitation::Accept(Audience { reader }) => reader,
            Elicitation::Decline | Elicitation::Cancel => "a general reader".to_owned(),
        };
        Ok::<_, PromptError>(format!("Summarize the report for {reader}."))
    });
    let mcp = FastMCP::new("reports").prompt(summarize);
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "reader": "the board" }))
        })
        .connect(&mcp)
        .await?;

    let prompt = client.get_prompt("summarize", json!({})).await?;

    let text = serde_json::to_value(prompt.messages)?[0]["content"]["text"].clone();
    assert_eq!(text, "Summarize the report for the board.");
    client.close().await?;
    Ok(())
}
```

A resource asks in the same way. The state a round seals is bound to the
prompt or resource it was sealed for, as it is to a tool and its
arguments:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitResult, ElicitationAction},
    resources::{Params, Resource, ResourceError},
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct Passphrase {
    passphrase: String,
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let vault = Resource::new("vault://{name}", |ctx: Context, params: Params| async move {
        let name: String = params.parse("name")?;
        Ok::<_, ResourceError>(match ctx.elicit::<Passphrase>("passphrase", "Passphrase?")? {
            Elicitation::Accept(Passphrase { passphrase }) if passphrase == "open" => {
                format!("the contents of {name}")
            }
            _ => format!("{name} is locked"),
        })
    })?;
    let mcp = FastMCP::new("vaults").resource(vault);
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "passphrase": "open" }))
        })
        .connect(&mcp)
        .await?;

    let result = client.read_resource("vault://taxes").await?;

    let text = serde_json::to_value(result.contents)?[0]["text"].clone();
    assert_eq!(text, "the contents of taxes");
    client.close().await?;
    Ok(())
}
```

## Clients that cannot answer

A client declares the elicitation capability with each request when it can
show the user a form. The fastmcp-sdk client declares it only when you gave
it an elicitation handler. The server does not send a question to a client
that did not declare the capability. The call fails instead with the
protocol's missing-capability error: JSON-RPC code -32021, with
`{"requiredCapabilities": {"elicitation": {}}}` in its data. Over HTTP the
response status is 400.

The server also checks the mode. A form-mode question needs `form` in the
client's `elicitation` capability, or an empty `elicitation` object, which
the spec treats as form mode. A URL-mode request, which `ctx.elicit_url` makes, needs `url`. A client
that lacks the mode gets the same -32021 error, with
`{"elicitation": {"url": {}}}` or `{"elicitation": {"form": {}}}` in
`requiredCapabilities`. The fastmcp-sdk client declares `form` when it has
an `on_elicitation` handler, and `url` when it has an `on_url_elicitation`
handler.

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
the protocol allows, such as a sampling result or the client's roots, build
the request from the types in `fastmcp::protocol` and return
`ToolError::input_required(InputRequired::new([(key, request)]))`. On the
next round, `ctx.input_response::<R>(key)` returns the client's answer as
an `R`, which is `ElicitResult` for an elicitation, `CreateMessageResult`
for a sampling request, or `ListRootsResult` for a roots request. It
returns `None` when the client has not answered `key`, or when its answer
is not an `R`, and a handler that gets `None` asks. A request can hold any
number of requests, and the handler reads each answer by its key. The
answers of earlier rounds stay available.

The same capability check applies to every request: a sampling request to
a client that did not declare `sampling` fails the call with -32021 naming
`sampling`. MCP 2026-07-28 deprecates sampling and roots (SEP-2577), so
code that names their types needs `#[expect(deprecated, reason = "...")]`:

```rust
#![expect(deprecated, reason = "2026-07-28 deprecates sampling and roots")]

use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::InputRequired,
    protocol::{
        CreateMessageRequest, CreateMessageRequestParams, CreateMessageResult, InputRequest,
        ListRootsRequest, ListRootsResult, Root, SamplingMessage,
    },
    tool, tools,
    tools::ToolError,
};
use serde_json::json;

/// Greet the user in the language of the client's first root.
#[tool]
fn greet(ctx: Context) -> Result<String, ToolError> {
    let roots = ctx.input_response::<ListRootsResult>("roots");
    let greeting = ctx.input_response::<CreateMessageResult>("greeting");
    let (Some(roots), Some(greeting)) = (roots, greeting) else {
        let messages = vec![SamplingMessage::user_text("Write a short greeting")];
        let sampling = CreateMessageRequestParams::new(messages, 50);
        return Err(ToolError::input_required(InputRequired::new([
            (
                "greeting".to_owned(),
                InputRequest::CreateMessage(CreateMessageRequest::new(sampling)),
            ),
            (
                "roots".to_owned(),
                InputRequest::ListRoots(ListRootsRequest::default()),
            ),
        ])));
    };
    let text = greeting.message.content.first().and_then(|block| block.as_text());
    Ok(format!(
        "{} ({} roots)",
        text.map_or("", |text| text.text.as_str()),
        roots.roots.len()
    ))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("greeter").tools(tools![greet]);
    let client = Client::builder()
        .on_sampling(|_| async {
            Ok(CreateMessageResult::new(
                SamplingMessage::assistant_text("Hello!"),
                "a-model".to_owned(),
            ))
        })
        .roots([Root::new("file:///work")])
        .connect(&mcp)
        .await?;

    let result = client.call_tool("greet", json!({})).await?;

    assert_eq!(result.text(), Some("Hello! (1 roots)"));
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

The fastmcp-sdk client answers at most 10 rounds of one call. A tool that
asks a new question on every round fails on the client with
`ClientError::Connect` and the message `input_required did not complete
within 10 MRTR rounds`.

## Asking the client to call again

A tool can end a round without a question, to make the client call again
later with the state it stored, for example while a job it started is
still running. Return `ToolError::input_required(InputRequired::default())`
after `ctx.set_request_state`. The round ends with only the sealed state,
and the fastmcp-sdk client waits before it calls again: 50 milliseconds
after the first such round, doubling up to 250 milliseconds. These rounds
count toward the same limit of 10.

## Sealed request state

The answers so far and the value from `set_request_state` travel to the
client in `requestState`, and the client sends them back. The client is not
trusted with them: the server signs the state with HMAC-SHA256 and binds
it to the call it belongs to. A retry is refused when its state was sealed
for a different tool, prompt, or resource, for different arguments, for a
different caller, by a server with a different name, or when the state is
older than its time to live. The client gets
one error for all of these, a JSON-RPC invalid-params error with the
message `Invalid or expired requestState`.

Sealing signs the state and does not encrypt it, so a client can read what
you store. Keep secrets out of `set_request_state`.

The state is bound to the caller. When the request carries an access
token, the binding includes a SHA-256 digest of the token's client id, its
`iss` claim, and its subject, so another user who obtains a `requestState`
cannot use it: the retry gets the same invalid-params error as a tampered
state. A request without a token, over stdio or to a server that does not
authenticate, has no caller and the binding includes nothing for it.

A state can be replayed until it expires, by the caller it was sealed for:
the signature and the time to live do not make it single-use. A handler
that must act once, such as one that charges a card after a confirmation,
records that it acted, for example in a store keyed by the call.

The server reads an answer whether or not it asked for it in an earlier
round: `elicit` reads only the key it is given, and a client that answers
before it is asked could as well answer when asked. Only the answers that
the handler read in a round go into the next sealed state, so an answer
the handler never asked for is dropped, as SEP-2322 says a server should
ignore what it does not recognize. An answer that an earlier round sealed
wins over a later answer under the same key, so a retry cannot change an
answer the tool already acted on. An answer that is not a JSON object, as
every kind of answer is, gets a JSON-RPC invalid-params error, and so do
`inputResponses` that total more than 256 KiB.

Middleware sees each round of a tool, a prompt, or a resource that asks:
`on_call_tool`, `on_get_prompt`, and `on_read_resource` get the
input-required result as the response of the first round, and a retry that
carries `inputResponses` runs the chain again. The server masks error
details once, after the middleware has seen the error, and masking leaves
a bad answer's message and invalid-params code as they are.

An answer that breaks the form is a tool error in a tool. A prompt or a
resource has no error result, so it gets a JSON-RPC invalid-params error
(-32602) with the same message.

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
