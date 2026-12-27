//! Transforms on a server and on a provider, through the in-memory client.

#![expect(
    clippy::unwrap_used,
    clippy::panic,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    Context, FastMCP,
    client::Client,
    prompts::{Arguments, Prompt},
    protocol::{self, CallToolResult, JsonObject},
    providers::Namespace,
    resources::{Params, Resource},
    tools::Tool,
};
use serde_json::json;

mod as_tools;
mod namespace;
mod search;
mod tool_transform;

fn echo(name: &str) -> Tool {
    let reply = name.to_owned();
    Tool::new(name, move |_: Context, _: JsonObject| {
        let reply = reply.clone();
        async move { reply }
    })
}

fn weather() -> FastMCP {
    FastMCP::new("weather")
        .tool(echo("forecast"))
        .resource(Resource::new("data://today", |_: Context, _: Params| async { "sunny" }).unwrap())
        .resource(
            Resource::new(
                "data://city/{name}",
                |_: Context, params: Params| async move {
                    format!("weather in {}", params.get("name").unwrap())
                },
            )
            .unwrap(),
        )
        .prompt(Prompt::new("ask", |_: Context, _: Arguments| async {
            "what is the weather?"
        }))
}

fn text(result: &CallToolResult) -> String {
    result.content[0].as_text().unwrap().text.clone()
}

fn read_text(result: &protocol::ReadResourceResult) -> (String, String) {
    match &result.contents[0] {
        protocol::ResourceContents::TextResourceContents { uri, text, .. } => {
            (uri.clone(), text.clone())
        }
        other => panic!("not text: {other:?}"),
    }
}

async fn connect(mcp: &FastMCP) -> Client {
    Client::connect(mcp).await.unwrap()
}

async fn tool_names(client: &Client) -> Vec<String> {
    let tools = client.list_tools().await.unwrap();
    tools.iter().map(|tool| tool.name.to_string()).collect()
}

#[tokio::test]
async fn a_namespace_transform_renames_everything_the_server_serves() {
    let server = weather().add_transform(Namespace::new("w"));
    let client = connect(&server).await;

    let tools = tool_names(&client).await;
    let called = client.call_tool_raw("w_forecast", json!({})).await.unwrap();
    let fixed = client.read_resource("data://w/today").await.unwrap();
    let templated = client.read_resource("data://w/city/oslo").await.unwrap();
    let prompt = client.get_prompt("w_ask", json!({})).await.unwrap();
    let old = client
        .call_tool_raw("forecast", json!({}))
        .await
        .unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        (
            tools,
            text(&called),
            read_text(&fixed),
            read_text(&templated)
        ),
        (
            vec!["w_forecast".to_owned()],
            "forecast".to_owned(),
            ("data://w/today".to_owned(), "sunny".to_owned()),
            (
                "data://w/city/oslo".to_owned(),
                "weather in oslo".to_owned()
            ),
        )
    );
    assert_eq!(
        (prompt.messages.len(), old.to_string()),
        (1, "unknown tool: forecast (-32602)".to_owned())
    );
}

#[tokio::test]
async fn a_mounted_server_uses_its_transformed_names_during_lookup() {
    let child = weather().add_transform(Namespace::new("w"));
    let server = FastMCP::new("gateway").mount(&child, Some("lib"));
    let client = connect(&server).await;
    let called = client
        .call_tool_raw("lib_w_forecast", json!({}))
        .await
        .unwrap();
    let fixed = client.read_resource("data://lib/w/today").await.unwrap();
    let city = client
        .read_resource("data://lib/w/city/oslo")
        .await
        .unwrap();
    let prompt = client.get_prompt("lib_w_ask", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&called), "forecast");
    assert_eq!(read_text(&fixed).1, "sunny");
    assert_eq!(read_text(&city).1, "weather in oslo");
    assert_eq!(prompt.messages.len(), 1);
}

struct Identity;

impl fastmcp::transforms::Transform for Identity {}

#[tokio::test]
async fn a_transform_with_default_methods_leaves_tools_unchanged() {
    let server = weather().add_transform(Identity);
    let client = connect(&server).await;
    let names = tool_names(&client).await;
    let result = client.call_tool_raw("forecast", json!({})).await.unwrap();
    client.close().await.unwrap();
    assert_eq!(names, ["forecast"]);
    assert_eq!(text(&result), "forecast");
}
