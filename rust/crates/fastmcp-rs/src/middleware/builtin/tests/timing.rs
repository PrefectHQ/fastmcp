use std::io;

use rstest::rstest;
use serde_json::json;
use tracing::Level;

use super::support::{Captured, failing, server, without_duration};
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{DetailedTimingMiddleware, TimingMiddleware},
    prompts::{Arguments, Prompt},
    resources::{Params, Resource},
};

#[tokio::test]
async fn each_request_is_timed() {
    let (captured, _guard) = Captured::start();
    let client = Client::connect(&server(TimingMiddleware::new()))
        .await
        .unwrap();

    client.list_tools().await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        without_duration(captured.messages()),
        [
            "Request server/discover completed in Nms",
            "Request tools/list completed in Nms"
        ]
    );
}

fn refused() -> io::Error {
    io::Error::new(io::ErrorKind::ConnectionRefused, "upstream refused")
}

#[rstest]
#[case::masked(true, "Request tools/call failed after Nms: (details hidden)")]
#[case::unmasked(false, "Request tools/call failed after Nms: upstream refused")]
#[tokio::test]
async fn a_failed_request_says_how_long_it_ran(#[case] mask: bool, #[case] logged: &str) {
    let (captured, _guard) = Captured::start();
    let mcp = FastMCP::new("s")
        .mask_error_details(mask)
        .tool(failing("fails", refused))
        .middleware(TimingMiddleware::new());
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool_raw("fails", json!({})).await.unwrap();
    client.close().await.unwrap();

    let messages = without_duration(captured.messages());
    assert_eq!(messages.last().map(String::as_str), Some(logged));
}

#[tokio::test]
async fn the_timing_level_is_chosen_and_errors_can_show_details() {
    let (captured, _guard) = Captured::start();
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .tool(failing("fails", refused))
        .middleware(
            TimingMiddleware::new()
                .level(Level::DEBUG)
                .error_details(true),
        );
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool_raw("fails", json!({})).await.unwrap();
    client.close().await.unwrap();

    let events = captured.events();
    let last = events.last().unwrap();
    assert_eq!(
        (last.0, without_duration(vec![last.1.clone()])),
        (
            Level::DEBUG,
            vec!["Request tools/call failed after Nms: upstream refused".to_owned()]
        )
    );
}

#[tokio::test]
async fn detailed_timing_names_what_ran() {
    let (captured, _guard) = Captured::start();
    let mcp = FastMCP::new("s")
        .tool(super::support::echo())
        .resource(
            Resource::new("file:///a", |_: Context, _: Params| async {
                Ok::<_, crate::resources::ResourceError>("a".to_owned())
            })
            .unwrap(),
        )
        .prompt(Prompt::new("greet", |_: Context, _: Arguments| async {
            Ok::<_, crate::prompts::PromptError>("hi".to_owned())
        }))
        .middleware(DetailedTimingMiddleware::new());
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool("echo", json!({})).await.unwrap();
    client.read_resource("file:///a").await.unwrap();
    client.get_prompt("greet", json!({})).await.unwrap();
    client.list_tools().await.unwrap();
    client.list_resources().await.unwrap();
    client.list_resource_templates().await.unwrap();
    client.list_prompts().await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        without_duration(captured.messages()),
        [
            "Tool 'echo' completed in Nms",
            "Resource 'file:///a' completed in Nms",
            "Prompt 'greet' completed in Nms",
            "List tools completed in Nms",
            "List resources completed in Nms",
            "List resource templates completed in Nms",
            "List prompts completed in Nms",
        ]
    );
}

#[tokio::test]
async fn detailed_timing_logs_a_failure_with_its_name() {
    let (captured, _guard) = Captured::start();
    let mcp = FastMCP::new("s")
        .tool(failing("fails", refused))
        .middleware(DetailedTimingMiddleware::new());
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool_raw("fails", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        without_duration(captured.messages()),
        ["Tool 'fails' failed after Nms: upstream refused"]
    );
}
