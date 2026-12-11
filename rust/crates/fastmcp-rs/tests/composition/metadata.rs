//! Component metadata through a mount: a namespace changes a component's
//! name or URI and nothing else, so its title, tags, icons, meta, and size
//! reach the parent's clients as the child's see them, as in Python.

use fastmcp::{
    Context, FastMCP,
    prompts::{Arguments, Prompt},
    protocol::{Icon, JsonObject},
    resources::{Params, Resource},
    tools::Tool,
};
use serde_json::{Value, json};

use super::connect;

fn meta() -> JsonObject {
    serde_json::from_value(json!({ "team": "weather" })).unwrap()
}

/// A server with one tool, resource, template, and prompt, each with every
/// display field and tags set.
fn described() -> FastMCP {
    let icon = || Icon::new("https://a.example/icon.svg");
    let read = |_: Context, _: Params| async { "sunny" };
    FastMCP::new("child")
        .tool(
            Tool::new("forecast", |_: Context, _: JsonObject| async { "sunny" })
                .title("Forecast")
                .tags(["daily"])
                .icons([icon()])
                .meta(Value::Object(meta())),
        )
        .resource(
            Resource::new("data://today", read)
                .unwrap()
                .title("Today")
                .tags(["daily"])
                .icons([icon()])
                .meta(meta())
                .size(5),
        )
        .resource(
            Resource::new("data://city/{name}", read)
                .unwrap()
                .title("City")
                .tags(["daily"])
                .icons([icon()]),
        )
        .prompt(
            Prompt::new("ask", |_: Context, _: Arguments| async { "ask" })
                .title("Ask")
                .tags(["daily"])
                .icons([icon()])
                .meta(meta()),
        )
}

/// What a client of `mcp` lists, as JSON.
async fn listed(mcp: &FastMCP) -> Value {
    let client = connect(mcp).await;
    let listed = json!({
        "tool": client.list_tools().await.unwrap()[0],
        "resource": client.list_resources().await.unwrap()[0],
        "template": client.list_resource_templates().await.unwrap()[0],
        "prompt": client.list_prompts().await.unwrap()[0],
    });
    client.close().await.unwrap();
    listed
}

#[tokio::test]
async fn a_namespace_changes_only_the_name_or_uri_of_what_a_mounted_server_lists() {
    let child = described();
    let parent = FastMCP::new("parent").mount(&child, Some("w"));

    let mut expected = listed(&child).await;
    expected["tool"]["name"] = json!("w_forecast");
    expected["resource"]["uri"] = json!("data://w/today");
    expected["template"]["uriTemplate"] = json!("data://w/city/{name}");
    expected["prompt"]["name"] = json!("w_ask");

    assert_eq!(listed(&parent).await, expected);
}
