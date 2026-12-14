//! MCP Apps: a tool that links to a `ui://` resource, and the extension a
//! server with either advertises.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    FastMCP,
    apps::{UI_EXTENSION_ID, UI_MIME_TYPE},
    client::Client,
    protocol::{ClientConfig, ProtocolVersion},
    resource, resources, tool, tools,
};
use rmcp::service::{ClientLifecycleMode, ClientServiceExt};
use rstest::rstest;
use serde_json::{Value, json};

/// The dashboard tool.
#[tool(ui = "ui://weather/dashboard")]
fn dashboard() -> &'static str {
    "open the dashboard"
}

#[resource("ui://weather/dashboard")]
fn dashboard_html() -> &'static str {
    "<!doctype html><p>Weather</p>"
}

#[tool]
fn plain() -> &'static str {
    "plain"
}

#[resource("config://app")]
fn config() -> &'static str {
    "{}"
}

/// The `capabilities.extensions` that `mcp` advertises, read with rmcp's
/// own client so the raw value is visible.
async fn extensions(mcp: FastMCP) -> Value {
    let (server_io, client_io) = tokio::io::duplex(4096);
    let (read, write) = tokio::io::split(server_io);
    tokio::spawn(async move { mcp.serve_io(read, write).await });
    let lifecycle = ClientLifecycleMode::Discover {
        preferred_versions: vec![ProtocolVersion::V_2026_07_28],
    };
    let client = ClientConfig::default()
        .serve_with_lifecycle(client_io, lifecycle)
        .await
        .unwrap();
    let extensions = json!(client.peer_info().unwrap().capabilities.extensions);
    client.cancel().await.unwrap();
    extensions
}

fn apps_entry() -> Value {
    json!({ UI_EXTENSION_ID: { "mimeTypes": [UI_MIME_TYPE] } })
}

#[rstest]
#[case::tool_and_resource(
    FastMCP::new("s").tools(tools![dashboard]).resources(resources![dashboard_html]),
    apps_entry()
)]
#[case::tool_only(FastMCP::new("s").tools(tools![dashboard]), apps_entry())]
#[case::resource_only(FastMCP::new("s").resources(resources![dashboard_html]), apps_entry())]
#[case::neither(FastMCP::new("s").tools(tools![plain]).resources(resources![config]), Value::Null)]
#[tokio::test]
async fn ui_components_advertise_the_apps_extension(
    #[case] mcp: FastMCP,
    #[case] advertised: Value,
) {
    assert_eq!(extensions(mcp).await, advertised);
}

#[tokio::test]
async fn a_ui_resource_is_served_as_an_app() {
    let mcp = FastMCP::new("s").resources(resources![dashboard_html]);
    let client = Client::connect(&mcp).await.unwrap();

    let listed = client.list_resources().await.unwrap();
    let read = client
        .read_resource("ui://weather/dashboard")
        .await
        .unwrap();

    assert_eq!(
        (json!(listed[0].mime_type), json!(read.contents)),
        (
            json!(UI_MIME_TYPE),
            json!([{
                "uri": "ui://weather/dashboard",
                "mimeType": "text/html;profile=mcp-app",
                "text": "<!doctype html><p>Weather</p>"
            }])
        )
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_tool_links_to_its_resource() {
    let client = Client::connect(&FastMCP::new("s").tools(tools![dashboard]))
        .await
        .unwrap();

    let tools = client.list_tools().await.unwrap();

    assert_eq!(
        json!(tools[0].meta),
        json!({
            "fastmcp": { "tags": [] },
            "ui": { "resourceUri": "ui://weather/dashboard" }
        })
    );
    client.close().await.unwrap();
}
