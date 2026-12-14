---
title: Apps
description: Link a tool to an HTML page that an MCP Apps host shows alongside the tool's result.
---

A tool's result is text and JSON, which is fine for a model but often poor
for the person reading along. Monthly sales read better as a chart, and a
list of flights reads better as a table you can sort. The MCP Apps
extension lets a tool name an HTML page, and a host that supports the
extension shows that page in a sandboxed frame next to the conversation,
with the tool's result as its data.

fastmcp-rs 0.1.0 supports apps at the protocol level: it links a tool to a
page, serves the page as a resource, configures the page's sandbox, and
advertises the extension. You
write the HTML and its JavaScript yourself. Python FastMCP's app framework
and UI components are not part of this release.

## Linking a tool to a page

An app has two parts:

1. A resource that holds the page. Its URI uses the `ui://` scheme, and its
   MIME type is `fastmcp::apps::UI_MIME_TYPE`, which is
   `text/html;profile=mcp-app`. A `ui://` resource gets that MIME type
   unless you name another, so you do not have to set it.
2. A tool marked `#[tool(ui = "ui://...")]`, which names that resource.
   `ui` sets `_meta.ui.resourceUri` on the tool, which is where a host
   looks for the page. A tool built with `Tool::new` gets the same with
   `.ui("ui://...")`.

The tool itself is an ordinary tool. Its structured result is what the page
receives, so return `Json<T>`:

```rust
use fastmcp::{FastMCP, Json, apps::UI_MIME_TYPE, client::Client, resource, resources, tool, tools};
use schemars::JsonSchema;
use serde::Serialize;
use serde_json::json;

#[derive(Serialize, JsonSchema)]
struct SalesFigures {
    region: String,
    months: Vec<f64>,
}

/// Monthly sales for one region, shown as a chart.
#[tool(ui = "ui://sales/chart")]
fn sales_by_month(
    /// Sales region, such as emea.
    region: String,
) -> Json<SalesFigures> {
    Json(SalesFigures { region, months: vec![12.5, 14.0, 13.25] })
}

/// The chart that shows a region's monthly sales.
#[resource("ui://sales/chart")]
fn sales_chart() -> &'static str {
    "<!doctype html>\n<title>Sales</title>\n<canvas id=\"chart\"></canvas>"
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("sales")
        .tools(tools![sales_by_month])
        .resources(resources![sales_chart]);
    let client = Client::connect(&mcp).await?;

    let tools = client.list_tools().await?;
    assert_eq!(
        json!(tools[0].meta),
        json!({ "fastmcp": { "tags": [] }, "ui": { "resourceUri": "ui://sales/chart" } })
    );

    let page = client.read_resource("ui://sales/chart").await?;
    assert_eq!(
        json!(page.contents[0]),
        json!({
            "uri": "ui://sales/chart",
            "mimeType": UI_MIME_TYPE,
            "text": "<!doctype html>\n<title>Sales</title>\n<canvas id=\"chart\"></canvas>",
        })
    );
    client.close().await?;
    Ok(())
}
```

A page of any size reads better from a file than from a string literal.
`include_str!("chart.html")` compiles the file into the program, so the
binary needs nothing beside it at run time.

A tool's page must be a `ui://` URI. `#[tool(ui = "...")]` with another
scheme does not compile, and registering a tool whose `.ui(...)` names one
fails with `Error::InvalidTool`.

## Configuring the page

`AppConfig` is the typed form of the rest of `_meta.ui`, as the Python
library's `AppConfig` is. `Tool::app(config)` and `Resource::app(config)`
merge it into the component's `_meta.ui`, and only the fields you set are
sent:

| Builder | What it asks the host for |
| --- | --- |
| `csp(AppCsp)` | The origins the page may use: `connect_domains` for fetch and WebSocket, `resource_domains` for scripts, images, styles, and fonts, `frame_domains` for nested frames, and `base_uri_domains` for the document's base URI. |
| `permissions(AppPermissions)` | Browser features for the page's frame: `camera()`, `microphone()`, `geolocation()`, and `clipboard_write()`. A host may refuse, so the page checks before it uses one. |
| `domain(..)` | The dedicated origin to serve the page from. |
| `prefers_border(bool)` | Whether the page wants a visible border. |

`Tool::visibility` says who calls a tool: `AppVisibility::Model`,
`AppVisibility::App`, or both. A tool for the page alone, such as one that
refreshes a chart, lists `[AppVisibility::App]`, and a host keeps it from
the model. Visibility is a declaration for the host, not access control: a
direct `tools/call` still reaches the tool. `apps::model_visible(meta)`
reads it, for code that shows tools to a model itself, such as a search
tool.

```rust
use fastmcp::{
    Context, FastMCP, client::Client,
    apps::{AppConfig, AppCsp, AppPermissions, AppVisibility, model_visible},
    protocol::JsonObject,
    resources::{Params, Resource},
    tools::Tool,
};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let page = Resource::new("ui://sales/chart", |_: Context, _: Params| async {
        "<!doctype html><canvas></canvas>"
    })?
    .app(
        AppConfig::new()
            .csp(AppCsp::new().connect_domains(["https://api.example.com"]))
            .permissions(AppPermissions::new().clipboard_write())
            .prefers_border(false),
    );
    let refresh = Tool::new("refresh_chart", |_: Context, _: JsonObject| async { "refreshed" })
        .ui("ui://sales/chart")
        .visibility([AppVisibility::App]);
    let mcp = FastMCP::new("sales").resource(page).tool(refresh);
    let client = Client::connect(&mcp).await?;

    let listed = client.list_resources().await?;
    assert_eq!(
        json!(listed[0].meta),
        json!({ "fastmcp": { "tags": [] }, "ui": {
            "csp": { "connectDomains": ["https://api.example.com"] },
            "permissions": { "clipboardWrite": {} },
            "prefersBorder": false,
        } })
    );
    let tools = client.list_tools().await?;
    assert!(!model_visible(tools[0].meta.as_ref()));
    assert_eq!(client.call_tool("refresh_chart", json!({})).await?.text(), Some("refreshed"));
    assert_eq!(client.read_resource("ui://sales/chart").await?.contents.len(), 1);
    client.close().await?;
    Ok(())
}
```

## Checking the links

A host fetches a tool's page when it first shows the tool, so a page that
nothing serves shows up late and far from its cause.
`FastMCP::unserved_app_links()` returns each tool whose page no resource or
resource template of the server serves, as an `AppLink` that names the tool
and the URI, sorted by tool name. Call it in a test:

```rust
use fastmcp::{FastMCP, apps::AppLink, tool, tools};

/// Show the chart.
#[tool(ui = "ui://sales/chart")]
fn show_chart() -> &'static str {
    "shown"
}

fn main() {
    let mcp = FastMCP::new("sales").tools(tools![show_chart]);

    assert_eq!(
        mcp.unserved_app_links(),
        [AppLink { tool: "show_chart".to_owned(), uri: "ui://sales/chart".to_owned() }]
    );
    assert_eq!(show_chart(), "shown");
}
```

## The extension

A server advertises the MCP Apps extension when any tool links to a page or
any fixed resource has a `ui://` URI. Its capabilities then carry this
entry, which tells a host the server has pages to show:

```json
{
  "extensions": {
    "io.modelcontextprotocol/ui": {
      "mimeTypes": ["text/html;profile=mcp-app"]
    }
  }
}
```

`fastmcp::apps::UI_EXTENSION_ID` holds the extension's identifier,
`io.modelcontextprotocol/ui`. A server with neither kind of component
advertises nothing, so a host does not look for pages it does not have.
A resource template with a `ui://` URI does not count: a server whose only
app component is such a template does not advertise the extension.

## Hosts without apps

A host that does not support MCP Apps ignores `_meta.ui` and uses the
tool's result as it would any other. Write the tool's description and
result so the tool is still useful without the page.
