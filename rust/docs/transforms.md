# Transforms

A transform changes the components a server serves without changing the
code that registers them.  It can rename a tool, change its arguments, hide
it, add a tool of its own, or serve prompts and resources through tools for
clients that only call tools.  Transforms work as Python FastMCP's
`add_transform` does.

`fastmcp::transforms` holds the transforms Python FastMCP ships:

| Transform | What it does | Python FastMCP |
| --- | --- | --- |
| `providers::Namespace` | Prefixes every name and URI. | `Namespace` |
| `ToolTransform` | Renames and redescribes tools, and renames, retypes, hides, or sets defaults for their arguments. | `ToolTransform`, `Tool.from_tool`, `ArgTransform` |
| `PromptsAsTools` | Adds `list_prompts` and `get_prompt` tools. | `PromptsAsTools` |
| `ResourcesAsTools` | Adds `list_resources` and `read_resource` tools. | `ResourcesAsTools` |
| `RegexSearch` | Lists a `search_tools` tool that finds tools by a regular expression, and a `call_tool` tool, in place of the tools. | `RegexSearchTransform` |
| `Bm25Search` | The same, ranking tools by BM25 relevance to a natural-language query. | `BM25SearchTransform` |

## Adding a transform

`FastMCP::add_transform` applies a transform to everything the server
serves: its own components, its providers', and those of the servers it
mounts.  Transforms stack in the order they are added, and each one sees
the components as the transforms before it left them:

```rust
use fastmcp::{Context, FastMCP, client::Client, protocol::JsonObject, providers::Namespace, tools::Tool};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let forecast = Tool::new("forecast", |_: Context, _: JsonObject| async { "sunny" });
    let server = FastMCP::new("weather")
        .tool(forecast)
        .add_transform(Namespace::new("weather"));

    let client = Client::connect(&server).await?;
    let tools = client.list_tools().await?;
    let result = client.call_tool_raw("weather_forecast", json!({})).await?;
    client.close().await?;

    assert_eq!(tools[0].name, "weather_forecast");
    assert_eq!(result.content[0].as_text().unwrap().text, "sunny");
    Ok(())
}
```

A transform can be added while the server serves; the next request sees
it, and clients listening for list changes hear that every list changed.

To transform one provider's components only, wrap it in
`transforms::Transformed`, whose transforms apply before the namespace
`add_provider` gives it.  To transform what a mounted server serves, add
the transform to that server: a search transform on a mounted server
searches that server's tools.

## Hidden stays hidden

A transform sees only the components the caller may see, after their
[auth checks](auth-checks.md).  A component's own checks run again on the
component as the transforms leave it, as Python FastMCP runs them, so a
transform that gives a tool a restricted tag hides it from callers without
the scope.  When a parent transforms a mounted component, its checks
see the definition the parent serves. `AuthMiddleware` checks the tool
before a server or provider transforms it and again under its public
name. Removing a restricted tag cannot give a caller access, even when
a replacement function answers without calling the original tool.

A component the caller may not use answers exactly as one the server does
not have, under every name a transform gives it and under its old name:
a call, a read, a get, a completion, an `AuthMiddleware`'s lookup, a
handler's `ServerHandle::call_tool`, and the tools of `PromptsAsTools`,
`ResourcesAsTools`, and the search transforms.  An unknown-tool error
names the tool as the client called it, and so does the masked text of a
failure or a panic in a renamed tool.

A call over HTTP has its `Mcp-Param-*` headers checked once, by the HTTP
transport, against the tool the client called as the transforms serve it,
with the arguments the client sent.  A tool the transforms hide, or serve
under another name, answers a mismatched header as an unknown tool does.
A handler's own `ServerHandle::call_tool` has no headers and no header
check.

An error or a panic in a transform fails the request it serves: a list
fails with the error, and a call, read, or get of any component of that
kind fails, so nothing is served that the transform could not decide
about.

## Following a tool through its transforms

`ServerHandle::served_tool(name, ctx)` is the lookup a `tools/call` makes:
the tool that `name` reaches through the server's transforms, or `None`
when the caller may not use one.  The `ServedTool` it returns has the
definition the client sees, `key()`, Python's component key such as `tool:ops_ship@`, and
`name_before_transforms()`, the name the server's own registry or a
provider serves it by.  An extension that keys its settings by tool name
finds the setting of a renamed tool by that name.  A tool a transform
makes, such as `search_tools`, has none.

For [background tasks](tasks.md), `ServerHandle::find_tool` returns the
definition under the name the client called and the original tool's task
configuration. A tool a transform creates keeps its own task mode, even
when it takes the name of a registered task. The worker checks that the
tool still allows tasks before it runs each round.

## Writing a transform

A transform implements `transforms::Transform`.  Each list method takes the
components the layer below lists and returns the ones to show.  Each
lookup method gets the name or URI the client asked for and `next`, which
asks the layer below; a transform that renames a component maps the name
back before it asks, and answers `None` for the old name, so that what a
list shows is what a request reaches.  Every method has a default that
passes the layer below through:

```rust
use std::borrow::Cow;

use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::RequestError,
    protocol::JsonObject,
    tools::Tool,
    transforms::{Next, ServedTool, ToolKind, Transform},
};
use serde_json::json;

/// Serves every tool under `v1_` and its own name.
struct Versioned;

impl Transform for Versioned {
    async fn list_tools(
        &self,
        tools: Vec<ServedTool>,
        _: &Context,
    ) -> Result<Vec<ServedTool>, RequestError> {
        let renamed = tools.into_iter().map(|mut tool| {
            let name = format!("v1_{}", tool.definition().name);
            tool.definition_mut().name = Cow::Owned(name);
            tool
        });
        Ok(renamed.collect())
    }

    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> Result<Option<ServedTool>, RequestError> {
        let Some(inner) = name.strip_prefix("v1_") else {
            return Ok(None);
        };
        let found = next.get(inner, ctx).await?;
        Ok(found.map(|mut tool| {
            tool.definition_mut().name = Cow::Owned(name.to_owned());
            tool
        }))
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let greet = Tool::new("greet", |_: Context, _: JsonObject| async { "hello" });
    let server = FastMCP::new("greeter").tool(greet).add_transform(Versioned);

    let client = Client::connect(&server).await?;
    let result = client.call_tool_raw("v1_greet", json!({})).await?;
    let old = client.call_tool_raw("greet", json!({})).await;
    client.close().await?;

    assert_eq!(result.content[0].as_text().unwrap().text, "hello");
    assert!(old.is_err());
    Ok(())
}
```

A `Served` component pairs a definition with the handler that answers a
request for it, and keeps the component's auth checks and where it comes
from.  Change it with `definition_mut` or `with_definition`, and put a
handler around its own with `wrap`; the request a handler gets names the
component as the layer below found it, so a rename needs no other change.
`Served::new` builds a component of the transform's own, and
`ServedTool::from(tool)` turns a `Tool` into one.

## Changing tools

`ToolTransform` changes the tools its configs name, by their names in the
layer below, and passes every other tool through.  A `ToolTransformConfig`
can give a tool a new name, title, description, tags, `_meta`,
annotations, or output schema, and an `ArgTransform` per argument can
rename it, redescribe it, retype it, give it a default or examples, make
it required, or hide it.  A renamed tool answers to its new name only, and
a renamed argument reaches the tool by its old name:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    tools::Tool,
    transforms::{ArgTransform, ToolTransform, ToolTransformConfig},
};
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, schemars::JsonSchema)]
struct Search {
    q: String,
    debug: bool,
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let search = Tool::new("search", |_: Context, args: Search| async move {
        format!("{} (debug: {})", args.q, args.debug)
    });
    let config = ToolTransformConfig::new()
        .name("find_products")
        .description("Find products by name.")
        .argument("q", ArgTransform::new().name("query").description("The product name."))
        .argument("debug", ArgTransform::new().hide().default(json!(false)));
    let server = FastMCP::new("shop")
        .tool(search)
        .add_transform(ToolTransform::new([("search", config)])?);

    let client = Client::connect(&server).await?;
    let tools = client.list_tools().await?;
    let result = client.call_tool_raw("find_products", json!({"query": "lamp"})).await?;
    client.close().await?;

    assert_eq!(tools[0].name, "find_products");
    assert_eq!(tools[0].input_schema["required"], json!(["query"]));
    assert_eq!(result.content[0].as_text().unwrap().text, "lamp (debug: false)");
    Ok(())
}
```

The changed tool checks the transformed input schema before it calls a
replacement function or forwards the arguments. A call that leaves out
a required argument or gives an unknown one fails with
Python's messages, "Missing required argument(s)" and "Got unexpected
keyword argument(s)".  A hidden argument gets the `ArgTransform`'s
`default`, or a fresh value from its `default_factory` on each call, or
else the tool's own default; hiding a required argument with neither makes
the config unable to apply.

`ToolTransform::new` refuses two configs that give tools the same name and
an `ArgTransform` whose settings contradict each other.  The rest is
checked when a tool is listed or called, since a provider can add a tool at
any time: a config that cannot apply to its tool, such as one naming an
argument the tool does not have, hides the tool and logs why once.  The
tool's new name then reaches any other tool that has it.

An explicit `output_schema` that replaces the parent schema with a
non-object schema removes `structuredContent` from completed results,
unless the new schema sets `x-fastmcp-wrap-result` to `true`. The tool
keeps its text, error flag, metadata, and requests for input.

If you rename `a` to `b` and leave an existing `b` unchanged, the server
lists and calls the renamed tool.  When its checks deny a caller, that
caller sees neither tool.

The changed tool keeps the tool's auth checks, and they see it as
changed, so tags a config sets reach `_meta.fastmcp.tags` where
`restrict_tag` reads them.

To change what a call does, give the config a `function`.  It gets the
arguments by their new names, checked and with their defaults, and a
`Forward` whose `call` reaches the tool by the new names and whose
`call_raw` reaches it by the tool's own names:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    protocol::JsonObject,
    tools::Tool,
    transforms::{ArgTransform, Forward, ToolTransform, ToolTransformConfig},
};
use serde::Deserialize;
use serde_json::{Value, json};

#[derive(Deserialize, schemars::JsonSchema)]
struct Shout {
    text: String,
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let shout = Tool::new("shout", |_: Context, args: Shout| async move {
        args.text.to_uppercase()
    });
    let config = ToolTransformConfig::new()
        .argument("text", ArgTransform::new().name("message"))
        .function(|_: Context, mut args: JsonObject, forward: Forward| async move {
            let trimmed = args["message"].as_str().unwrap_or_default().trim().to_owned();
            args.insert("message".to_owned(), Value::from(trimmed));
            forward.call(args).await
        });
    let server = FastMCP::new("s")
        .tool(shout)
        .add_transform(ToolTransform::new([("shout", config)])?);

    let client = Client::connect(&server).await?;
    let result = client.call_tool_raw("shout", json!({"message": "  hi  "})).await?;
    client.close().await?;

    assert_eq!(result.content[0].as_text().unwrap().text, "HI");
    Ok(())
}
```

## Prompts and resources as tools

Add `PromptsAsTools` and `ResourcesAsTools` for clients that can call tools
but cannot render prompts or read resources. The original prompts and
resources stay available. The tools run through the server's middleware
with the same caller, and pass requests for input back to the client.

```rust
use fastmcp::{
    Context, FastMCP, client::Client,
    prompts::{Arguments, Prompt}, resources::{Params, Resource},
    transforms::{PromptsAsTools, ResourcesAsTools},
};
use serde_json::{Value, json};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let server = FastMCP::new("library")
        .prompt(Prompt::new("ask", |_: Context, _: Arguments| async { "What should I read?" }))
        .resource(Resource::new("books://today", |_: Context, _: Params| async { "Emma" })?)
        .add_transform(PromptsAsTools::new())
        .add_transform(ResourcesAsTools::new());

    let client = Client::connect(&server).await?;
    let prompt = client.call_tool_raw("get_prompt", json!({"name": "ask"})).await?;
    let book = client.call_tool_raw("read_resource", json!({"uri": "books://today"})).await?;
    client.close().await?;

    let rendered: Value = serde_json::from_str(&prompt.content[0].as_text().unwrap().text)?;
    assert_eq!(rendered["messages"][0]["content"], "What should I read?");
    assert_eq!(book.content[0].as_text().unwrap().text, "Emma");
    Ok(())
}
```

Call `list_prompts` or `list_resources` with `{}` to get a JSON array as
text. The resource list includes URI templates. Fill in the parameters
before calling `read_resource`. A single resource returns text or base64
for binary data. Multiple contents return a JSON array with `content` and
`mime_type` for each part. To supply prompt arguments, pass an
`arguments` object alongside `name` to `get_prompt`.

## Tool search

For a server with many tools, let the model search their definitions
before choosing what to call. `RegexSearch` and `Bm25Search` list
`search_tools` and `call_tool`. A client that already has the name of a
tool can still call it directly. Searches and calls through `call_tool`
exclude tools visible only to an app.

```rust
use fastmcp::{
    Context, FastMCP, client::Client, protocol::JsonObject, tools::Tool,
    transforms::{Bm25Search, SearchOptions},
};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let options = SearchOptions::new().always_visible(["help"]).max_results(3);
    let server = FastMCP::new("library")
        .tool(Tool::new("help", |_: Context, _: JsonObject| async { "Search for a book." }))
        .tool(Tool::new("latest_book", |_: Context, _: JsonObject| async { "Emma" }))
        .add_transform(Bm25Search::new(options));

    let client = Client::connect(&server).await?;
    let found = client.call_tool_raw("search_tools", json!({"query": "book"})).await?;
    let results = found.structured_content.unwrap();
    let name = &results["result"][0]["name"];
    let book = client.call_tool_raw("call_tool", json!({"name": name})).await?;
    client.close().await?;

    assert_eq!(name, "latest_book");
    assert_eq!(book.content[0].as_text().unwrap().text, "Emma");
    Ok(())
}
```

Both searches check tool names and descriptions and the names and
descriptions of their arguments. They return at most five definitions by
default. An empty search result has an empty `result` array and no text
blocks. Tools named in `always_visible` stay in the list and are excluded
from search results. Use `search_tool_name` and `call_tool_name` to avoid
name conflicts.

`Bm25Search` ranks matches by relevance to the words in `query`, after
Unicode NFKC normalization. `RegexSearch` takes a case-insensitive
`pattern` in the Rust `regex` crate's syntax. Invalid patterns and those
longer than 1,000 characters return no matches. Between tools, the search
checks whether it has spent a second or read over a mebibyte of text and
returns the matches so far if either limit has been reached.

## What differs from Python FastMCP

- A transform's list methods take and return `Served` components, which
  carry their handler, as Python's `Tool` objects do; a lookup returns
  one too, so there is no separate call method on `Transform`.
- Python's `Visibility` and `VersionFilter` transforms are not here yet.
- A list-changed notification about a component is sent to the listeners
  that may see it as the server registers it; a transform that hides a
  component by a tag it adds does not narrow who hears that it changed.
