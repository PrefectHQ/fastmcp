---
title: Completion
description: Suggest values for a prompt's arguments and a resource template's variables while the user types.
---

A client can ask a server for suggestions while a user fills in a prompt
argument or a resource template variable, with `completion/complete`. The
request names the prompt or template, the argument, what the user has typed
so far, and the values already chosen for the other arguments. The server
answers with at most 100 candidate values.

A prompt or template completes one argument at a time, and a server can also
set one completer for everything no component completes. The server
declares the `completions` capability once at least one of them exists, and
a server that has never had one answers `completion/complete` with
method-not-found.

## Completing a prompt argument

`Prompt::complete(argument, completer)` completes the argument named
`argument`. The completer is called with the request's `Context` and a
`CompletionRequest`, and returns the candidates that match
`request.value`. It should filter its candidates by that value, so that the
list narrows as the user types.

```rust
use std::collections::HashMap;

use fastmcp::{
    Context, FastMCP,
    client::Client,
    completion::CompletionRequest,
    prompts::{Arguments, Prompt},
    protocol::Reference,
};

const THEMES: [&str; 3] = ["nature", "night", "love"];

async fn write_poem(_: Context, arguments: Arguments) -> Result<String, fastmcp::prompts::PromptError> {
    let theme: String = arguments.get("theme")?;
    Ok(format!("Write a poem about {theme}."))
}

async fn themes(_: Context, request: CompletionRequest) -> Vec<&'static str> {
    THEMES
        .into_iter()
        .filter(|theme| theme.starts_with(&request.value))
        .collect()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let poem = Prompt::new("write_poem", write_poem)
        .argument::<String>("theme", Some("What the poem is about."))
        .argument_title("theme", "Theme")
        .complete("theme", themes);
    let client = Client::connect(&FastMCP::new("Poems").prompt(poem)).await?;

    let completion = client
        .complete(Reference::for_prompt("write_poem"), "theme", "n", HashMap::new())
        .await?;

    assert_eq!(completion.values, ["nature", "night"]);
    client.close().await?;
    Ok(())
}
```

`Prompt::argument_title` sets the human-readable title that clients list for
an argument, before or after `argument` declares it. A prompt that completes an argument it does not declare, or
titles one it does not declare, logs a warning.

## Completing a template variable

`Resource::complete(variable, completer)` does the same for a variable of a
resource template. A client names the template by its URI template, as
listed by `resources/templates/list`, or by a URI the template serves.

```rust
use std::collections::HashMap;

use fastmcp::{
    Context, FastMCP,
    client::Client,
    completion::{Completion, CompletionRequest},
    protocol::Reference,
    resources::{Params, Resource},
};

async fn read_note(_: Context, _: Params) -> &'static str {
    "A note."
}

async fn titles(_: Context, request: CompletionRequest) -> Completion {
    let mut values = vec!["alpha".to_owned(), "beta".to_owned()];
    values.retain(|title| title.starts_with(&request.value));
    Completion::new(values).total(2)
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let notes = Resource::new("notes://{title}", read_note)?.complete("title", titles);
    let client = Client::connect(&FastMCP::new("Notes").resource(notes)).await?;

    let completion = client
        .complete(Reference::for_resource("notes://{title}"), "title", "a", HashMap::new())
        .await?;

    assert_eq!((completion.values, completion.total), (vec!["alpha".to_owned()], Some(2)));
    client.close().await?;
    Ok(())
}
```

## With the attributes

`#[prompt]` takes `complete(argument = completer)` and
`argument_titles(argument = "Title")`, and `#[resource]` takes
`complete(variable = completer)` for a template. Each entry becomes the
`complete` or `argument_title` call above. Naming an argument the prompt
does not have, or a variable its URI template does not have, is a compile
error.

```rust
use std::collections::HashMap;

use fastmcp::{
    Context, FastMCP, client::Client, completion::CompletionRequest, prompt, prompts,
    protocol::Reference, resource, resources,
};

async fn themes(_: Context, request: CompletionRequest) -> Vec<&'static str> {
    let themes = ["nature", "night", "love"];
    themes.into_iter().filter(|theme| theme.starts_with(&request.value)).collect()
}

/// Write a poem.
#[prompt(complete(theme = themes), argument_titles(theme = "Theme"))]
fn write_poem(theme: String) -> String {
    format!("Write a poem about {theme}.")
}

/// A note.
#[resource("notes://{title}", complete(title = themes))]
fn note(title: String) -> String {
    format!("A note on {title}.")
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Poems")
        .prompts(prompts![write_poem])
        .resources(resources![note]);
    let client = Client::connect(&mcp).await?;

    let theme = client
        .complete(Reference::for_prompt("write_poem"), "theme", "n", HashMap::new())
        .await?;
    let title = client
        .complete(Reference::for_resource("notes://{title}"), "title", "l", HashMap::new())
        .await?;
    let listed = client.list_prompts().await?;

    assert_eq!(theme.values, ["nature", "night"]);
    assert_eq!(title.values, ["love"]);
    let arguments = listed[0].arguments.as_deref().unwrap_or_default();
    assert_eq!(arguments[0].title.as_deref(), Some("Theme"));
    client.close().await?;
    Ok(())
}
```

## What a completer returns

A completer returns a `Vec` of strings, a `Completion`, or either of those
in a `Result`. A `Completion` also carries `total`, the number of values
that match in all, and `has_more`, for a completer that returns only part of
a larger set.

A response holds at most 100 values. When a completer returns more, the
server keeps the first 100, sets `total` to the number returned unless the
completer set it, and sets `has_more`.

An error becomes the request's error as any handler's does. A
`ProtocolError` reaches the client as it is, and any other error reaches it
with its text replaced when the server sets `mask_error_details`. A
completer that panics fails its request with the masked text and leaves the
server running.

## One completer for the server

`FastMCP::completion(completer)` sets a completer for every request that no
component's completer answers, as Python FastMCP's `@mcp.completion` does. It
receives the prompt or template in `request.reference`. A completer on a
prompt or template wins over it for that argument.

```rust
use std::collections::HashMap;

use fastmcp::{
    Context, FastMCP,
    client::Client,
    completion::CompletionRequest,
    prompts::{Arguments, Prompt},
    protocol::Reference,
};

async fn essay(_: Context, _: Arguments) -> &'static str {
    "Write an essay."
}

async fn complete_anything(_: Context, request: CompletionRequest) -> Vec<String> {
    vec![format!("{}-{}", request.argument, request.value)]
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Essays")
        .prompt(Prompt::new("essay", essay).argument::<String>("topic", None))
        .completion(complete_anything);
    let client = Client::connect(&mcp).await?;

    let completion = client
        .complete(Reference::for_prompt("essay"), "topic", "ru", HashMap::new())
        .await?;

    assert_eq!(completion.values, ["topic-ru"]);
    client.close().await?;
    Ok(())
}
```

## Choices that differ from Python

- A reference that names no prompt or template the server has is answered
  with invalid params (-32602), as the specification asks, and no completer
  runs. So is one that names a prompt or template the caller may not see,
  under its own `auth` checks or `AuthMiddleware`. Python FastMCP answers
  both with no values. Either way a completer cannot be used to find out
  which components exist.
- An argument that nothing completes has no values, with no error.
- Once the server declares `completions` it keeps declaring it, so a client
  that read the capability is never later answered with method-not-found.
  When no completer answers an argument, the response has no values.
- A client may name a template by a URI it serves. The server picks the
  template as `resources/read` does, the first one in registration order
  that matches, and `request.reference` holds the reference as the client
  sent it.

Middleware sees the request in its `on_complete` hook; see
[Middleware](middleware.md). A server that completes only in middleware
does not declare the capability on its own, so set a server-wide completer
too if clients check for it. To call a completer in a unit test, build its
request with `CompletionRequest::new`.
