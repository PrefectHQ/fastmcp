---
title: Prompts
description: Offer reusable message templates that users pick and fill in.
---

A prompt is a message template that a user picks, such as "review this
code" or "summarize this ticket". The client lists the server's prompts,
usually as commands the user can choose from; the user fills in the
arguments, and the server returns the messages to start the conversation
with. Use a prompt when the user decides what to ask. For an operation the
model decides to run, use a [tool](tools.md).

## Registering a prompt

`#[prompt]` turns a function into a prompt, and `prompts![..]` collects
prompts for `FastMCP::prompts`. The function's name is the prompt's name,
its doc comment is the description, and each parameter is an argument.

```rust
use fastmcp::{FastMCP, client::Client, prompt, prompts, prompts::Message};
use serde_json::json;

/// Ask for a code review.
#[prompt]
fn review_code(
    /// The code to review.
    code: String,
    /// The language the code is written in.
    language: Option<String>,
) -> Vec<Message> {
    let language = language.unwrap_or_else(|| "text".to_owned());
    vec![Message::user(format!("Review this {language} code:\n{code}"))]
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("Reviews").prompts(prompts![review_code])).await?;

    let listed = client.list_prompts().await?;
    assert_eq!(
        serde_json::to_value(&listed)?,
        json!([{
            "name": "review_code",
            "_meta": { "fastmcp": { "tags": [] } },
            "description": "Ask for a code review.",
            "arguments": [
                { "name": "code", "description": "The code to review.", "required": true },
                { "name": "language", "description": "The language the code is written in.", "required": false }
            ]
        }])
    );

    let result = client
        .get_prompt("review_code", json!({ "code": "x = 1", "language": "python" }))
        .await?;
    let message = serde_json::to_value(&result.messages[0])?;
    assert_eq!(message["role"], "user");
    assert_eq!(message["content"]["text"], "Review this python code:\nx = 1");
    client.close().await?;
    Ok(())
}
```

Like `#[tool]`, `#[prompt]` keeps the function callable and adds a hidden
struct of the same name, so the same rules about name collisions and the
`dead_code` warning apply ([Tools](tools.md#registering-a-tool) explains
them). Registering a second prompt with the same name replaces the first,
and the server logs a warning through `tracing`.

## Arguments

MCP sends every prompt argument as a string, so a prompt's parameter types
are the ones that read from text:

| Parameter type | How the text is read |
| --- | --- |
| `String` | as it is |
| an integer, a float, or `bool` | parsed with `FromStr` |
| `Json<T>` | decoded as JSON into `T`, which implements `Deserialize` and `JsonSchema` |
| `Option<T>` of any of these | optional; absent is `None` |

An argument is read by its parameter name, so `#[serde]` and `#[schemars]`
attributes, which only tools use, fail to compile on a prompt's parameters.

Every other parameter is required. For a parameter that is not a `String`,
the description the client lists ends with the JSON schema of its value,
the way Python FastMCP writes it, so the user and the model know what to
type.

A required argument that is missing, or text that does not parse, is an
invalid-params error that names the argument and says what it must be,
such as `invalid arguments: "times" must be an integer from 0 to 255, not
"many"` or `invalid arguments: "values" is required`. The function does not
run.

```rust
use fastmcp::{FastMCP, Json, client::{Client, ClientError}, prompt, prompts};
use serde_json::json;

/// Summarize the totals of a list of numbers.
#[prompt]
fn summarize(
    /// How many times to repeat the summary.
    times: u8,
    /// The numbers to add up.
    values: Json<Vec<i64>>,
) -> String {
    let total: i64 = values.0.iter().sum();
    vec![format!("The total is {total}."); usize::from(times)].join(" ")
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("Sums").prompts(prompts![summarize])).await?;

    let listed = client.list_prompts().await?;
    let times = serde_json::to_value(&listed[0].arguments)?[0].clone();
    assert_eq!(
        times["description"],
        "How many times to repeat the summary.\n\nProvide a value matching the following JSON schema: {\"format\":\"uint8\",\"maximum\":255,\"minimum\":0,\"type\":\"integer\"}. Encode non-string values as JSON."
    );

    let arguments = json!({ "times": "2", "values": "[1, 2, 3]" });
    let result = client.get_prompt("summarize", arguments).await?;
    assert_eq!(
        serde_json::to_value(&result.messages[0])?["content"]["text"],
        "The total is 6. The total is 6."
    );

    let error = client
        .get_prompt("summarize", json!({ "times": "many", "values": "[]" }))
        .await
        .unwrap_err();
    assert!(matches!(
        &error,
        ClientError::Protocol(e)
            if e.code() == -32602
                && e.message() == r#"invalid arguments: "times" must be an integer from 0 to 255, not "many""#
    ));
    client.close().await?;
    Ok(())
}
```

A prompt function can also take `ctx: Context` or `ctx: &Context` and
`State<T>` parameters, which fastmcp fills in and clients do not list, as
for a tool ([Tools](tools.md#context-and-state)). A prompt can ask the user
for input with `ctx.elicit`; see
[Elicitation](elicitation.md#asking-from-a-prompt-or-a-resource).

## Return values

A prompt returns the messages that start a conversation:

| Return type | Messages |
| --- | --- |
| `String` or `&'static str` | one message from the user |
| `Message` | that message |
| `Vec<Message>` | those messages, in order |
| `PromptResult` | the messages, with a description and `_meta` |

A function can also return a `Result` of one of these with an error type
that converts into `PromptError`.

`Message::user` and `Message::assistant` make a text message from either
role. `Message::new` takes a role and any content block, such as an image or
an embedded resource. An assistant message writes the start of the model's
reply, which sets the format of what the model writes next.

`PromptResult` sets a description for this rendering of the prompt, in
place of the prompt's own description, and the result's `_meta`.

```rust
use fastmcp::{FastMCP, client::Client, prompt, prompts, prompts::{Message, PromptResult}};
use serde_json::json;

/// Start a ticket triage.
#[prompt]
fn triage(ticket: String) -> PromptResult {
    PromptResult::new([
        Message::user(format!("Triage this ticket:\n{ticket}")),
        Message::assistant("Severity:"),
    ])
    .description(format!("Triage of: {ticket}"))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("Support").prompts(prompts![triage])).await?;

    let result = client.get_prompt("triage", json!({ "ticket": "Login fails" })).await?;
    let result = serde_json::to_value(&result)?;
    assert_eq!(result["description"], "Triage of: Login fails");
    assert_eq!(result["messages"][1]["role"], "assistant");
    assert_eq!(result["messages"][1]["content"]["text"], "Severity:");
    client.close().await?;
    Ok(())
}
```

## Options

Arguments to `#[prompt(..)]` set what clients see:

| Argument | Effect |
| --- | --- |
| `name = "..."` | The prompt's name, in place of the function's name. |
| `description = "..."` | The description, in place of the doc comment. |
| `title = "..."` | A human-readable title for clients to show. |
| `tags = ["a", "b"]` | Tags, sent in `_meta.fastmcp.tags`. |
| `icons = [...]` | Icons for clients to show beside the prompt: any expression that `Prompt::icons` takes. |
| `complete(arg = ...)` | A completer for each named argument, passed to `Prompt::complete`; see [completion](completion.md).  Naming a parameter that is not a prompt argument is a compile error. |
| `auth = ...` | Checks a request must pass to see or get the prompt: any expression that `Prompt::auth` takes. See [auth checks](auth-checks.md). |
| `argument_titles(arg = "...")` | A human-readable title for each named argument, passed to `Prompt::argument_title`. |
| `crate = "..."` | The path to fastmcp, when your crate renames the dependency or reaches fastmcp through another crate that re-exports it. |

```rust
use fastmcp::{FastMCP, client::Client, prompt, prompts};
use serde_json::json;

/// Write a short greeting.
#[prompt(name = "greet", title = "Greeting", tags = ["social"])]
fn greeting(name: String) -> String {
    format!("Write a one-line greeting for {name}.")
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("Greeter").prompts(prompts![greeting])).await?;

    let listed = serde_json::to_value(&client.list_prompts().await?)?;
    assert_eq!(listed[0]["name"], "greet");
    assert_eq!(listed[0]["title"], "Greeting");
    assert_eq!(listed[0]["_meta"], json!({ "fastmcp": { "tags": ["social"] } }));
    client.close().await?;
    Ok(())
}
```

## Errors

A prompt has no error result of its own, so a failed prompt is a JSON-RPC
error, which `Client::get_prompt` returns as `ClientError::Protocol`.

- `PromptError::new(message)` is an internal error with your message, which
  the client sees even when the server masks error details.
- `PromptError::protocol(error)` sends the `ProtocolError` you give, such as
  `ProtocolError::invalid_params` for an argument the function rejects. A
  `ProtocolError` also converts with `?` or `.into()`, and masking does not
  hide it.
- Any other error type that implements `std::error::Error` converts into a
  `PromptError` with `?`, as an unexpected error. With
  `mask_error_details(true)` on the server, the client sees
  `Error rendering prompt 'name'`, which names the prompt, in place of its
  message, as Python FastMCP sends, and
  the server logs the original through `tracing`.

A function that panics does not stop the server; the client gets an
internal error with the masked message. That holds for a `Prompt::new`
handler that panics before it returns its future, too.

```rust
use fastmcp::{
    FastMCP, ProtocolError, client::{Client, ClientError}, prompt, prompts,
    prompts::PromptError,
};
use serde_json::json;

/// Repeat a word.
#[prompt]
fn repeat(word: String, times: u8) -> Result<String, PromptError> {
    if times == 0 {
        return Err(PromptError::protocol(ProtocolError::invalid_params(
            "times must be at least 1",
        )));
    }
    Ok(vec![word; usize::from(times)].join(" "))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("Echo").prompts(prompts![repeat])).await?;

    let error = client
        .get_prompt("repeat", json!({ "word": "hi", "times": "0" }))
        .await
        .unwrap_err();
    assert!(matches!(
        &error,
        ClientError::Protocol(e) if e.code() == -32602 && e.message() == "times must be at least 1"
    ));
    client.close().await?;
    Ok(())
}
```

## Prompts without macros

`Prompt::new` builds a prompt from a name and a closure that takes the
`Context` and the request's `Arguments`. Declare each argument with
`Prompt::argument::<T>(name, description)`, so that clients can list it,
and read it in the closure with `arguments.get::<T>(name)`, which returns
the same invalid-params error as the attribute. Builder methods set
`description`, `title`, `tags`, `icons`, and `meta`. `meta` merges its keys
into the prompt's `_meta`, as `Tool::meta` does. Explicit tags take
precedence over tags from `meta`. Prompts list `_meta.fastmcp.tags` as `[]`
when neither source supplies tags.

```rust
use fastmcp::{
    Context, FastMCP, client::Client,
    prompts::{Arguments, Prompt, PromptError},
};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let explain = Prompt::new("explain", |_: Context, arguments: Arguments| async move {
        let topic: String = arguments.get("topic")?;
        let depth: Option<u8> = arguments.get("depth")?;
        Ok::<_, PromptError>(format!("Explain {topic} at depth {}.", depth.unwrap_or(1)))
    })
    .description("Explain a topic.")
    .argument::<String>("topic", Some("What to explain."))
    .argument::<Option<u8>>("depth", None);
    let client = Client::connect(&FastMCP::new("Teacher").prompt(explain)).await?;

    let result = client.get_prompt("explain", json!({ "topic": "lifetimes" })).await?;
    assert_eq!(
        serde_json::to_value(&result.messages[0])?["content"]["text"],
        "Explain lifetimes at depth 1."
    );
    client.close().await?;
    Ok(())
}
```

`prompts::of::<review_code>()` returns the `Prompt` of a `#[prompt]`
function, for further builder calls.
