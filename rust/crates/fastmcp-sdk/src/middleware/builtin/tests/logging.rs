use rstest::rstest;
use serde_json::{Value, json};
use tracing::Level;

use super::support::{Captured, failing, server, without_duration};
use crate::{
    FastMCP,
    client::Client,
    middleware::{LoggingMiddleware, StructuredLoggingMiddleware},
    server::handler::Handler,
};

async fn call_echo(mcp: &FastMCP) {
    let client = Client::connect(mcp).await.unwrap();
    client.call_tool("echo", json!({ "a": 1 })).await.unwrap();
    client.close().await.unwrap();
}

#[tokio::test]
async fn text_messages_start_then_succeed() {
    let (captured, _guard) = Captured::start();
    let middleware = LoggingMiddleware::new().methods(["tools/call"]);

    call_echo(&server(middleware)).await;

    assert_eq!(
        without_duration(captured.messages()),
        [
            "event=request_start method=tools/call source=client",
            "event=request_success method=tools/call source=client duration_ms=N",
        ]
    );
}

#[tokio::test]
async fn structured_messages_are_json_objects() {
    let (captured, _guard) = Captured::start();
    let middleware = StructuredLoggingMiddleware::new().methods(["tools/call"]);

    call_echo(&server(middleware)).await;

    let messages = captured.messages();
    let success: Value = serde_json::from_str(&messages[1]).unwrap();
    assert_eq!(
        (
            messages[0].as_str(),
            &success["event"],
            &success["method"],
            success["duration_ms"].is_number()
        ),
        (
            r#"{"event": "request_start", "method": "tools/call", "source": "client"}"#,
            &json!("request_success"),
            &json!("tools/call"),
            true
        )
    );
}

#[tokio::test]
async fn every_method_is_logged_by_default() {
    let (captured, _guard) = Captured::start();

    call_echo(&server(LoggingMiddleware::new())).await;

    let starts: Vec<String> = captured
        .messages()
        .into_iter()
        .filter(|message| message.contains("_start"))
        .collect();
    assert_eq!(
        starts,
        [
            "event=request_start method=server/discover source=client",
            "event=request_start method=tools/call source=client"
        ]
    );
}

#[rstest]
#[case::payload(
    LoggingMiddleware::new().include_payloads(true),
    r#"event=request_start method=tools/call source=client payload={"arguments":{"a":1},"name":"echo"}"#
)]
#[case::length_and_tokens(
    LoggingMiddleware::new().include_payload_length(true).estimate_payload_tokens(true),
    "event=request_start method=tools/call source=client payload_tokens=8 payload_length=35"
)]
#[case::cut(
    LoggingMiddleware::new().include_payloads(true).max_payload_length(Some(5)),
    "event=request_start method=tools/call source=client payload={\"arg..."
)]
#[case::serializer(
    LoggingMiddleware::new().include_payloads(true).payload_serializer(|_| Ok("custom".to_owned())),
    "event=request_start method=tools/call source=client payload=custom"
)]
#[tokio::test]
async fn the_start_message_carries_the_payload_options(
    #[case] middleware: LoggingMiddleware,
    #[case] start: &str,
) {
    let (captured, _guard) = Captured::start();

    call_echo(&server(middleware.methods(["tools/call"]))).await;

    assert_eq!(captured.messages()[0], start);
}

#[tokio::test]
async fn a_failing_serializer_warns_and_logs_json() {
    let (captured, _guard) = Captured::start();
    let middleware = LoggingMiddleware::new()
        .methods(["tools/call"])
        .include_payloads(true)
        .payload_serializer(|_| Err("nope".to_owned()));

    call_echo(&server(middleware)).await;

    let events = captured.events();
    assert_eq!(
        (events[0].clone(), events[1].0),
        (
            (
                Level::WARN,
                "Failed to serialize payload due to nope: request tools/call client.".to_owned()
            ),
            Level::INFO
        )
    );
}

#[tokio::test]
async fn structured_payloads_are_not_cut_by_default() {
    let (captured, _guard) = Captured::start();
    let middleware = StructuredLoggingMiddleware::new()
        .methods(["tools/call"])
        .include_payloads(true);

    call_echo(&server(middleware)).await;

    assert_eq!(
        captured.messages()[0],
        r#"{"event": "request_start", "method": "tools/call", "source": "client", "payload": "{\"arguments\":{\"a\":1},\"name\":\"echo\"}"}"#
    );
}

#[rstest]
#[case::error(Level::ERROR)]
#[case::warn(Level::WARN)]
#[case::info(Level::INFO)]
#[case::debug(Level::DEBUG)]
#[case::trace(Level::TRACE)]
#[tokio::test]
async fn messages_are_logged_at_the_chosen_level(#[case] level: Level) {
    let (captured, _guard) = Captured::start();
    let middleware = LoggingMiddleware::new()
        .methods(["tools/call"])
        .level(level);

    call_echo(&server(middleware)).await;

    let levels: Vec<Level> = captured
        .events()
        .into_iter()
        .map(|(level, _)| level)
        .collect();
    assert_eq!(levels, [level, level]);
}

#[rstest]
#[case::masked_hides_the_text(true, false, "error=(details hidden)")]
#[case::masked_with_details(true, true, "error=upstream refused")]
#[case::unmasked(false, false, "error=upstream refused")]
#[tokio::test]
async fn an_error_is_logged_as_far_as_the_client_sees_it(
    #[case] mask: bool,
    #[case] details: bool,
    #[case] logged: &str,
) {
    let (captured, _guard) = Captured::start();
    let middleware = LoggingMiddleware::new()
        .methods(["tools/call"])
        .error_details(details);
    let mcp = FastMCP::new("s")
        .mask_error_details(mask)
        .tool(failing("fails", || {
            std::io::Error::new(std::io::ErrorKind::ConnectionRefused, "upstream refused")
        }))
        .middleware(middleware);
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool_raw("fails", json!({})).await.unwrap();
    client.close().await.unwrap();

    let events = captured.events();
    let error = &events[1];
    assert_eq!(
        (error.0, without_duration(vec![error.1.clone()])),
        (
            Level::ERROR,
            vec![format!(
                "event=request_error method=tools/call source=client duration_ms=N {logged}"
            )]
        )
    );
}

#[tokio::test]
async fn a_notification_is_logged_as_a_notification() {
    let (captured, _guard) = Captured::start();
    let mcp = FastMCP::new("s").middleware(LoggingMiddleware::new());
    let handler = Handler::new(mcp.freeze(false).unwrap());

    handler.notify("x/ping", None).await;

    assert_eq!(
        without_duration(captured.messages()),
        [
            "event=notification_start method=x/ping source=client",
            "event=notification_success method=x/ping source=client duration_ms=N"
        ]
    );
}
