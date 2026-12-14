//! Visibility across lists and direct requests.

#![expect(
    clippy::unwrap_used,
    reason = "fixture setup errors should fail the test"
)]

use fastmcp::{
    Context, FastMCP,
    client::Client,
    prompts::{Arguments, Prompt},
    protocol::JsonObject,
    providers::Namespace,
    resources::{Params, Resource},
    tools::Tool,
    visibility::{ComponentKind, Match},
};
use serde_json::json;

fn echo(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: JsonObject| async { "ok" })
}

fn weather() -> FastMCP {
    FastMCP::new("weather")
        .tool(echo("forecast").tags(["private"]))
        .tool(echo("sunrise"))
        .resource(Resource::new("data://today", |_: Context, _: Params| async { "sunny" }).unwrap())
        .resource(
            Resource::new("data://city/{name}", |_: Context, _: Params| async {
                "clear"
            })
            .unwrap(),
        )
        .prompt(Prompt::new("forecast", |_: Context, _: Arguments| async {
            "weather?"
        }))
}

async fn names(client: &Client) -> Vec<String> {
    client
        .list_tools()
        .await
        .unwrap()
        .into_iter()
        .map(|tool| tool.name.to_string())
        .collect()
}

#[tokio::test]
async fn only_and_later_rules_apply_to_all_requests() {
    let server = weather().enable_only(Match::default().tags(["private"]));
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(names(&client).await, ["forecast"]);
    assert_eq!(client.list_prompts().await.unwrap().len(), 0);
    assert_eq!(client.list_resources().await.unwrap().len(), 0);
    assert_eq!(client.list_resource_templates().await.unwrap().len(), 0);
    assert!(client.get_prompt("forecast", json!({})).await.is_err());
    assert!(client.read_resource("data://city/oslo").await.is_err());
    assert!(client.read_resource("data://today").await.is_err());

    let handle = server.handle();
    handle.enable(Match::default().names(["forecast", "data://today"]));
    handle.disable(
        Match::default()
            .names(["forecast"])
            .components([ComponentKind::Tool]),
    );
    assert_eq!(names(&client).await.len(), 0);
    assert!(client.get_prompt("forecast", json!({})).await.is_ok());
    assert!(client.read_resource("data://today").await.is_ok());
    assert_eq!(
        client
            .call_tool_raw("forecast", json!({}))
            .await
            .unwrap_err()
            .to_string(),
        "unknown tool: forecast (-32602)"
    );
    handle.enable(Match::default().keys(["tool:sunrise@", "template:data://city/{name}@"]));
    assert_eq!(names(&client).await, ["sunrise"]);
    assert!(client.read_resource("data://city/oslo").await.is_ok());
    client.close().await.unwrap();
}

#[tokio::test]
async fn visibility_uses_the_served_name_and_respects_the_child() {
    let child = weather().disable(Match::default().tags(["private"]));
    let server = FastMCP::new("parent")
        .mount(&child, Some("child"))
        .add_transform(Namespace::new("outer"))
        .disable(Match::default().names(["outer_child_sunrise"]));
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(names(&client).await.len(), 0);
    assert!(
        client
            .call_tool_raw("outer_child_sunrise", json!({}))
            .await
            .is_err()
    );
    assert!(
        client
            .call_tool_raw("outer_child_forecast", json!({}))
            .await
            .is_err()
    );
    child.handle().enable(Match::all());
    assert_eq!(names(&client).await, ["outer_child_forecast"]);
    client.close().await.unwrap();
}

#[tokio::test]
async fn disabled_local_tool_blocks_a_mounted_twin() {
    let child = FastMCP::new("child").tool(echo("forecast"));
    let server = weather()
        .mount(&child, None)
        .disable(Match::default().tags(["private"]));
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(names(&client).await, ["sunrise"]);
    assert!(client.call_tool_raw("forecast", json!({})).await.is_err());
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_skill_cannot_list_a_disabled_file() {
    let skill = fastmcp::skills::Skill::new("triage", "Sort bugs.", "Read reports.").unwrap();
    let server = FastMCP::new("s")
        .skill(skill)
        .disable(Match::default().names(["skill://triage/SKILL.md"]));
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(client.list_skills().await.unwrap().len(), 0);
    assert!(
        client
            .read_resource("skill://triage/SKILL.md")
            .await
            .is_err()
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn visibility_applies_to_injected_tools_and_registry_lookups() {
    let server = weather()
        .middleware(fastmcp::middleware::ToolInjectionMiddleware::new([echo(
            "extra",
        )]))
        .disable(Match::all());
    let handle = server.handle();
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(names(&client).await.len(), 0);
    assert!(client.call_tool_raw("extra", json!({})).await.is_err());
    assert!(handle.get_tool("forecast").is_none());
    assert!(handle.get_prompt("forecast").is_none());
    assert!(handle.get_resource("data://today").is_none());
    assert!(handle.get_resource_template("data://city/oslo").is_none());
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_allowlist_can_select_a_transformed_name_for_the_manifest_and_calls() {
    let server = weather()
        .add_transform(Namespace::new("w"))
        .enable_only(Match::default().names(["w_forecast"]));
    let manifest = server.manifest().await.unwrap();
    let client = Client::connect(&server).await.unwrap();
    let result = client.call_tool_raw("w_forecast", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(manifest.tools.len(), 1);
    assert_eq!(manifest.tools[0].name, "w_forecast");
    assert_eq!(manifest.resources.len(), 0);
    assert_eq!(result.content[0].as_text().unwrap().text, "ok");
}
