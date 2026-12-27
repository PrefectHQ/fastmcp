//! Client notifications over HTTP run through the middleware, as Python
//! `FastMCP` runs them, and then rmcp answers 202.

use std::sync::{Arc, Mutex};

use axum::{
    body::Body,
    http::{Request, StatusCode},
};
use rstest::rstest;
use serde_json::{Value, json};

use super::{meta, post, send, server};
use crate::{
    FastMCP,
    auth::tests::TableProvider,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
    transport::HttpConfig,
};

#[derive(Clone, Default)]
struct Notes(Arc<Mutex<Vec<String>>>);

impl Notes {
    fn seen(&self) -> Vec<String> {
        self.0.lock().unwrap().clone()
    }
}

impl Middleware for Notes {
    async fn on_notification(
        &self,
        message: Message,
        next: MessageNext,
    ) -> Result<Reply, RequestError> {
        let params = message.params().unwrap_or(Value::Null);
        self.0
            .lock()
            .unwrap()
            .push(format!("{} {params}", message.method()));
        next.run(message).await
    }
}

fn noted() -> (FastMCP, Notes) {
    let notes = Notes::default();
    (server().middleware(notes.clone()), notes)
}

const HEADERS: [(&str, &str); 2] = [
    ("mcp-protocol-version", "2026-07-28"),
    ("mcp-method", "notifications/roots/list_changed"),
];

fn notification(method: &str, params: &Value) -> Value {
    json!({"jsonrpc": "2.0", "method": method, "params": params})
}

async fn status(mcp: &FastMCP, request: Request<Body>) -> StatusCode {
    let service = mcp.http_service_with(&HttpConfig::default()).unwrap();
    send(service, request).await.0
}

#[tokio::test]
async fn a_notification_runs_the_middleware_and_is_still_accepted() {
    let (mcp, notes) = noted();
    let body = notification(
        "notifications/roots/list_changed",
        &json!({"_meta": meta()}),
    );

    let status = status(&mcp, post("localhost", &body, &HEADERS)).await;

    assert_eq!(status, StatusCode::ACCEPTED);
    assert_eq!(notes.seen().len(), 1);
    assert!(notes.seen()[0].starts_with("notifications/roots/list_changed "));
}

#[tokio::test]
async fn a_custom_notification_reaches_the_middleware_with_its_params() {
    let (mcp, notes) = noted();
    let body = notification("com.example/ping", &json!({"n": 1}));

    status(&mcp, post("localhost", &body, &HEADERS)).await;

    assert_eq!(notes.seen(), [r#"com.example/ping {"n":1}"#]);
}

#[rstest]
#[case::a_request(json!({"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {"_meta": meta()}}))]
#[case::a_batch(json!([{"jsonrpc": "2.0", "method": "x"}]))]
#[case::a_method_that_is_not_text(json!({"jsonrpc": "2.0", "method": 7}))]
#[case::not_a_message(json!({"hello": "world"}))]
#[tokio::test]
async fn only_a_notification_reaches_the_notification_hook(#[case] body: Value) {
    let (mcp, notes) = noted();

    status(&mcp, post("localhost", &body, &HEADERS)).await;

    assert_eq!(notes.seen(), Vec::<String>::new());
}

#[tokio::test]
async fn a_body_that_is_not_json_is_left_to_rmcp() {
    let (mcp, notes) = noted();
    let request = Request::post("/mcp")
        .header("host", "localhost")
        .header("content-type", "application/json")
        .header("accept", "application/json, text/event-stream")
        .body(Body::from("{not json"))
        .unwrap();

    let status = status(&mcp, request).await;

    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(notes.seen(), Vec::<String>::new());
}

#[tokio::test]
async fn a_refused_host_runs_no_hook() {
    let (mcp, notes) = noted();
    let body = notification("notifications/roots/list_changed", &json!({}));

    let status = status(&mcp, post("evil.example", &body, &HEADERS)).await;

    assert_eq!(status, StatusCode::MISDIRECTED_REQUEST);
    assert_eq!(notes.seen(), Vec::<String>::new());
}

#[tokio::test]
async fn a_missing_bearer_token_runs_no_hook() {
    let (mcp, notes) = noted();
    let mcp = mcp.auth(TableProvider::default().with("good", "client", &[]));
    let body = notification("notifications/roots/list_changed", &json!({}));

    let status = status(&mcp, post("localhost", &body, &HEADERS)).await;

    assert_eq!(status, StatusCode::UNAUTHORIZED);
    assert_eq!(notes.seen(), Vec::<String>::new());
}

#[tokio::test]
async fn a_body_over_the_limit_gets_413_and_runs_no_hook() {
    let (mcp, notes) = noted();
    let config = HttpConfig::default().max_request_body_bytes(16);
    let service = mcp.http_service_with(&config).unwrap();
    let body = notification(
        "notifications/roots/list_changed",
        &json!({"pad": "x".repeat(64)}),
    );

    let (status, _) = send(service, post("localhost", &body, &HEADERS)).await;

    assert_eq!(status, StatusCode::PAYLOAD_TOO_LARGE);
    assert_eq!(notes.seen(), Vec::<String>::new());
}

#[tokio::test]
async fn a_body_that_fails_while_streaming_gets_400_and_runs_no_hook() {
    let (mcp, notes) = noted();
    let broken = futures::stream::once(async {
        Err::<Vec<u8>, std::io::Error>(std::io::Error::other("reset"))
    });
    let request = Request::post("/mcp")
        .header("host", "localhost")
        .body(Body::from_stream(broken))
        .unwrap();

    let status = status(&mcp, request).await;

    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(notes.seen(), Vec::<String>::new());
}
