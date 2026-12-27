//! A client that declares the tasks extension, and the calls the tests
//! make with it: start a task, poll it until it settles, answer and cancel
//! it.

use std::{
    collections::HashMap,
    sync::atomic::{AtomicUsize, Ordering},
    time::Duration,
};

use axum::{body::Body, http::Request};
use fastmcp::{
    AccessToken, FastMCP,
    auth::{AuthProvider, VerifyError},
    client::{Client, ClientBuilder, ClientExtension},
    protocol::{
        CallToolRequestParams, CallToolResponse, CancelTaskParams, GetTaskParams, GetTaskResult,
        TASKS_EXTENSION_ID, TaskStatus, UpdateTaskParams,
    },
    transport::HttpService,
};
use http_body_util::BodyExt;
use serde_json::{Value, json};
use tower::ServiceExt;

/// A docket name no other test uses, so that each test's tasks, and the
/// limits that count them, are its own on the process's one `memory://`.
pub(crate) fn docket_name() -> String {
    static NEXT: AtomicUsize = AtomicUsize::new(0);
    format!("test-{}", NEXT.fetch_add(1, Ordering::Relaxed))
}

/// Declares the tasks extension on every request.
pub(crate) struct Tasks;

impl ClientExtension for Tasks {
    fn identifier(&self) -> &str {
        TASKS_EXTENSION_ID
    }
}

/// A client of `mcp`, in memory, that declares the tasks extension.
pub(crate) async fn connect(mcp: &FastMCP) -> Client {
    Client::builder()
        .extension(Tasks)
        .connect(mcp)
        .await
        .unwrap()
}

/// A client of `mcp`, in memory, built by `builder` with the tasks
/// extension added.
pub(crate) async fn connect_with(builder: ClientBuilder, mcp: &FastMCP) -> Client {
    builder.extension(Tasks).connect(mcp).await.unwrap()
}

/// Calls tool `name` once, with no input rounds, and returns the response
/// as it arrived, or the error's code and message.
pub(crate) async fn call(
    client: &Client,
    name: &str,
    arguments: Value,
) -> Result<CallToolResponse, (i32, String)> {
    let arguments = serde_json::from_value(arguments).unwrap();
    let params = CallToolRequestParams::new(name.to_owned()).with_arguments(arguments);
    client.peer().call_tool_once(params).await.map_err(error_of)
}

/// The code and message of a JSON-RPC error.
#[expect(clippy::panic, reason = "a transport error fails the test")]
pub(crate) fn error_of(error: rmcp::ServiceError) -> (i32, String) {
    match error {
        rmcp::ServiceError::McpError(data) => (data.code.0, data.message.to_string()),
        other => panic!("not a JSON-RPC error: {other}"),
    }
}

/// Calls tool `name` and returns the ID of the task it made.
#[expect(clippy::panic, reason = "the test requires a task response")]
pub(crate) async fn start(client: &Client, name: &str, arguments: Value) -> String {
    match call(client, name, arguments).await {
        Ok(CallToolResponse::Task(created)) => created.task.task_id,
        other => panic!("the call made no task: {other:?}"),
    }
}

/// `tasks/get` for task `id`, as JSON, or the error's code and message.
pub(crate) async fn get(client: &Client, id: &str) -> Result<Value, (i32, String)> {
    let result: GetTaskResult = client
        .peer()
        .get_task(GetTaskParams::new(id))
        .await
        .map_err(error_of)?;
    Ok(serde_json::to_value(result).unwrap())
}

/// Polls task `id` until its status is not `working`, and returns the last
/// `tasks/get` result.  It fails the test after 10 seconds.
pub(crate) async fn settle(client: &Client, id: &str) -> Value {
    let polled = tokio::time::timeout(Duration::from_secs(10), async {
        loop {
            let task = get(client, id).await.unwrap();
            if task["status"] != json!(TaskStatus::Working) {
                return task;
            }
            tokio::task::yield_now().await;
        }
    });
    polled.await.unwrap()
}

/// `tasks/update` with `responses`, or the error's code and message.
pub(crate) async fn update(
    client: &Client,
    id: &str,
    responses: Value,
) -> Result<(), (i32, String)> {
    let responses = serde_json::from_value(responses).unwrap();
    let params = UpdateTaskParams::new(id, responses);
    client.peer().update_task(params).await.map_err(error_of)
}

/// `tasks/cancel`, or the error's code and message.
pub(crate) async fn cancel(client: &Client, id: &str) -> Result<(), (i32, String)> {
    let params = CancelTaskParams::new(id);
    client.peer().cancel_task(params).await.map_err(error_of)
}

/// The keys of a task's outstanding input requests.
pub(crate) fn request_keys(task: &Value) -> Vec<String> {
    let requests = task["inputRequests"]
        .as_object()
        .cloned()
        .unwrap_or_default();
    requests.keys().cloned().collect()
}

/// The text of a completed task's result.
pub(crate) fn result_text(task: &Value) -> &str {
    task["result"]["content"][0]["text"].as_str().unwrap()
}

/// Accepts two users of client `app` and a service token with no subject.
#[derive(Clone)]
pub(crate) struct Users;

impl AuthProvider for Users {
    fn verify_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send {
        let users = HashMap::from([
            ("alice", Some("u-alice")),
            ("bob", Some("u-bob")),
            ("service", None),
        ]);
        let verified = users.get(token).map(|subject| {
            let mut verified = AccessToken::new(token, "app", Vec::<String>::new());
            verified.subject = subject.map(str::to_owned);
            verified
        });
        std::future::ready(verified.ok_or_else(|| VerifyError::invalid("unknown")))
    }
}

/// Send a bearer token through the real HTTP auth and dispatch layers.
pub(crate) async fn request(
    service: &HttpService,
    token: &str,
    method: &str,
    name: &str,
    mut params: Value,
) -> Value {
    params["_meta"] = json!({
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": { "name": "test", "version": "1" },
        "io.modelcontextprotocol/clientCapabilities": {
            "extensions": { "io.modelcontextprotocol/tasks": {} }
        }
    });
    let body = json!({"jsonrpc": "2.0", "id": 1, "method": method, "params": params});
    let request = Request::post("/mcp")
        .header("host", "localhost")
        .header("authorization", format!("Bearer {token}"))
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", method)
        .header("mcp-name", name)
        .body(Body::from(body.to_string()))
        .unwrap();
    let response = service.clone().oneshot(request).await.unwrap();
    let bytes = response.into_body().collect().await.unwrap().to_bytes();
    let body = std::str::from_utf8(&bytes).unwrap();
    serde_json::from_str(body.trim_start_matches("data: ").trim()).unwrap()
}
