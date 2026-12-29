//! Python's `tool_names`: a mounted server's tools under new names.

use fastmcp::FastMCP;
use rstest::rstest;
use serde_json::json;

use super::{connect, echo, read_text, text, weather};

#[rstest]
#[case::namespaced(Some("w"), "w_outlook", "w_forecast", "w_kept", "data://w/", "w_ask")]
#[case::bare(None, "outlook", "forecast", "kept", "data://", "ask")]
#[tokio::test]
async fn a_renamed_tool_is_served_under_its_new_name_only(
    #[case] namespace: Option<&str>,
    #[case] new: &str,
    #[case] old: &str,
    #[case] kept: &str,
    #[case] data: &str,
    #[case] prompt: &str,
) {
    let renames = [("forecast", "outlook")];
    let parent = FastMCP::new("parent").mount_with_tool_names(
        &weather().tool(echo("kept")),
        namespace,
        renames,
    );
    let client = connect(&parent).await;

    let tools = client.list_tools().await.unwrap();
    let called = client.call_tool_raw(new, json!({})).await.unwrap();
    let unknown = client.call_tool_raw(old, json!({})).await.unwrap_err();
    let read = client.read_resource(&format!("{data}today")).await.unwrap();
    let city = client
        .read_resource(&format!("{data}city/Oslo"))
        .await
        .unwrap();
    let resources = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let rendered = client.get_prompt(prompt, json!({})).await.unwrap();
    client.close().await.unwrap();

    let names: Vec<_> = tools.iter().map(|tool| tool.name.to_string()).collect();
    assert_eq!(
        (
            names,
            text(&called),
            unknown.to_string(),
            (read_text(&read).1, read_text(&city).1),
            (resources.len(), templates.len(), prompts.len()),
            rendered.messages.len()
        ),
        (
            vec![kept.to_owned(), new.to_owned()],
            "forecast".to_owned(),
            format!("unknown tool: {old} (-32602)"),
            ("sunny".to_owned(), "weather in Oslo".to_owned()),
            (1, 1, 1),
            1
        )
    );
}
