use std::{
    io,
    sync::{Arc, Mutex},
    time::Duration,
};

use rstest::rstest;
use serde_json::json;
use tracing::Level;

use super::support::{Captured, failing};
use crate::{
    Context, FastMCP, ProtocolError,
    client::Client,
    middleware::{ErrorClass, ErrorHandlingMiddleware},
    protocol::JsonObject,
    resources::{Params, Resource, ResourceError},
    tools::{Tool, ToolError},
};

fn io_error(kind: io::ErrorKind) -> io::Error {
    io::Error::new(kind, "upstream said no")
}

fn not_found() -> io::Error {
    io_error(io::ErrorKind::NotFound)
}

fn denied() -> io::Error {
    io_error(io::ErrorKind::PermissionDenied)
}

fn timed_out() -> io::Error {
    io_error(io::ErrorKind::TimedOut)
}

fn other() -> io::Error {
    io_error(io::ErrorKind::InvalidData)
}

fn bad_json() -> serde_json::Error {
    serde_json::from_str::<i32>("x").unwrap_err()
}

fn server(mask: bool, middleware: ErrorHandlingMiddleware) -> FastMCP {
    let elapsed = Tool::new("elapsed", |_: Context, _: JsonObject| async {
        let never = std::future::pending::<()>();
        tokio::time::timeout(Duration::ZERO, never).await?;
        Ok::<(), ToolError>(())
    });
    let message = Tool::new("message", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(ToolError::new("a plain message"))
    });
    let protocol = Tool::new("protocol", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(ToolError::protocol(ProtocolError::invalid_params("bad")))
    });
    let resource = Resource::new("file:///gone", |_: Context, _: Params| async {
        Err::<String, ResourceError>(not_found().into())
    })
    .unwrap();
    FastMCP::new("s")
        .mask_error_details(mask)
        .tool(failing("not_found", not_found))
        .tool(failing("denied", denied))
        .tool(failing("timed_out", timed_out))
        .tool(failing("other", other))
        .tool(failing("bad_json", bad_json))
        .tool(elapsed)
        .tool(message)
        .tool(protocol)
        .resource(resource)
        .middleware(middleware)
}

/// What a failed call of `tool` looks like to the client.
async fn call_error(mcp: &FastMCP, tool: &str) -> String {
    let client = Client::connect(mcp).await.unwrap();
    let error = client.call_tool_raw(tool, json!({})).await.unwrap_err();
    client.close().await.unwrap();
    error.to_string()
}

#[rstest]
#[case::not_found("not_found", "Not found: upstream said no (-32001)")]
#[case::denied("denied", "Permission denied: upstream said no (-32000)")]
#[case::timed_out("timed_out", "Request timeout: upstream said no (-32000)")]
#[case::elapsed("elapsed", "Request timeout: deadline has elapsed (-32000)")]
#[case::bad_json(
    "bad_json",
    "Invalid params: expected value at line 1 column 1 (-32602)"
)]
#[case::other("other", "Internal error: upstream said no (-32603)")]
#[case::message("message", "Internal error: a plain message (-32603)")]
#[case::protocol_error_is_kept("protocol", "bad (-32602)")]
#[tokio::test]
async fn an_unexpected_error_becomes_the_json_rpc_error_of_its_kind(
    #[case] tool: &str,
    #[case] expected: &str,
) {
    let mcp = server(false, ErrorHandlingMiddleware::new());

    let error = call_error(&mcp, tool).await;

    assert!(error.contains(expected), "{error}");
}

#[rstest]
#[case::not_found("not_found", "Not found (-32001)")]
#[case::other("other", "Internal error (-32603)")]
#[case::message_is_shown("message", "Internal error: a plain message (-32603)")]
#[tokio::test]
async fn a_masking_server_shows_only_what_the_client_sees_anyway(
    #[case] tool: &str,
    #[case] expected: &str,
) {
    let mcp = server(true, ErrorHandlingMiddleware::new());

    let error = call_error(&mcp, tool).await;

    assert!(error.contains(expected), "{error}");
}

#[tokio::test]
async fn error_details_shows_the_text_of_a_masked_error() {
    let mcp = server(true, ErrorHandlingMiddleware::new().error_details(true));

    let error = call_error(&mcp, "other").await;

    assert!(
        error.contains("Internal error: upstream said no"),
        "{error}"
    );
}

#[tokio::test]
async fn a_missing_resource_is_a_resource_error() {
    let mcp = server(false, ErrorHandlingMiddleware::new());
    let client = Client::connect(&mcp).await.unwrap();

    let error = client.read_resource("file:///gone").await.unwrap_err();
    client.close().await.unwrap();

    assert!(
        error
            .to_string()
            .contains("Resource not found: upstream said no"),
        "{error}"
    );
}

#[tokio::test]
async fn keep_errors_leaves_the_tool_error_for_the_server_to_send() {
    let mcp = server(false, ErrorHandlingMiddleware::new().keep_errors());
    let client = Client::connect(&mcp).await.unwrap();

    let result = client.call_tool_raw("other", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(result.is_error, Some(true));
}

#[tokio::test]
async fn errors_are_counted_by_kind_and_method() {
    let middleware = ErrorHandlingMiddleware::new();
    let mcp = server(false, middleware.clone());
    let client = Client::connect(&mcp).await.unwrap();

    for tool in ["not_found", "not_found", "message", "protocol"] {
        client.call_tool_raw(tool, json!({})).await.unwrap_err();
    }
    client.close().await.unwrap();

    let mut stats: Vec<_> = middleware.error_stats().into_iter().collect();
    stats.sort();
    assert_eq!(
        stats,
        [
            ("Not found:tools/call".to_owned(), 2),
            ("message:tools/call".to_owned(), 1),
            ("protocol(-32602):tools/call".to_owned(), 1),
        ]
    );
}

#[test]
fn the_stats_stop_growing_at_a_thousand_entries() {
    let middleware = ErrorHandlingMiddleware::new();

    for n in 0..1500 {
        middleware.record(format!("kind:method{n}"));
    }

    let stats = middleware.error_stats();
    assert_eq!(
        (stats.len(), stats.get("<other>").copied()),
        (1000, Some(501))
    );
}

#[tokio::test]
async fn the_error_is_logged_with_its_kind_and_method() {
    let (captured, _guard) = Captured::start();
    let mcp = server(false, ErrorHandlingMiddleware::new());

    call_error(&mcp, "not_found").await;

    assert_eq!(
        captured.events(),
        [(
            Level::ERROR,
            "Error in tools/call: Not found: upstream said no".to_owned()
        )]
    );
}

#[tokio::test]
async fn a_backtrace_can_be_added_to_the_log() {
    let (captured, _guard) = Captured::start();
    let mcp = server(
        false,
        ErrorHandlingMiddleware::new().include_backtrace(true),
    );

    call_error(&mcp, "not_found").await;

    let logged = captured.messages().remove(0);
    assert!(logged.contains('\n'), "{logged}");
}

#[tokio::test]
async fn the_callback_gets_each_original_error() {
    let seen = Arc::new(Mutex::new(Vec::new()));
    let record = Arc::clone(&seen);
    let middleware = ErrorHandlingMiddleware::new().on_error(move |error, method| {
        record.lock().unwrap().push(format!("{method}: {error}"));
    });
    let mcp = server(true, middleware);

    call_error(&mcp, "other").await;

    assert_eq!(
        *seen.lock().unwrap(),
        ["tools/call: upstream said no".to_owned()]
    );
}

#[tokio::test]
async fn a_classifier_runs_before_the_built_in_classes() {
    let middleware = ErrorHandlingMiddleware::new().classify(|_, method| {
        (method == "tools/call").then(|| ErrorClass::new(-32050, "Upstream"))
    });
    let mcp = server(false, middleware.clone());

    let error = call_error(&mcp, "not_found").await;

    assert!(
        error.contains("Upstream: upstream said no (-32050)"),
        "{error}"
    );
    assert!(middleware.error_stats().contains_key("Upstream:tools/call"));
}

#[tokio::test]
async fn a_classifier_that_declines_leaves_the_built_in_class() {
    let middleware = ErrorHandlingMiddleware::new().classify(|_, _| None);
    let mcp = server(false, middleware);

    let error = call_error(&mcp, "denied").await;

    assert!(error.contains("Permission denied"), "{error}");
}
