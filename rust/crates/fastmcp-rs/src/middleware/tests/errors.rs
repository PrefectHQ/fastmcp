//! How errors travel through the chain and what the client receives.

use std::{
    io,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use futures::{FutureExt, future::BoxFuture};
use rmcp::ErrorData;
use rstest::rstest;
use serde_json::json;

use super::{Seen, echo};
use crate::{
    Context, FastMCP, ProtocolError,
    client::Client,
    middleware::{Message, MessageNext, Middleware, Next, Reply, RequestError, Subject},
    prompts::{Arguments, Prompt},
    protocol::{CallToolResponse, ContentBlock, JsonObject, Tool},
    resources::{Params, Resource, ResourceError},
    server::logs::Logs,
    tools::{self, ToolError},
};

/// Records each error that comes back through `on_message`, with the kind
/// of its cause when the cause is an `io::Error`.
struct Observes(Seen);

impl Middleware for Observes {
    async fn on_message(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let reply = next.run(message).await;
        if let Err(error) = &reply {
            let cause = error
                .cause()
                .and_then(|cause| cause.downcast_ref::<io::Error>());
            self.0
                .push(format!("{error} {:?}", cause.map(io::Error::kind)));
        }
        reply
    }
}

fn refused() -> io::Error {
    io::Error::new(io::ErrorKind::ConnectionRefused, "upstream refused")
}

fn failing_tool() -> tools::Tool {
    tools::Tool::new("fails", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(refused().into())
    })
}

fn failing_resource() -> Resource {
    Resource::new("file:///fails", |_: Context, _: Params| async {
        Err::<String, ResourceError>(refused().into())
    })
    .unwrap()
}

fn failing_prompt() -> Prompt {
    Prompt::new("fails", |_: Context, _: Arguments| async {
        Err::<String, crate::prompts::PromptError>(refused().into())
    })
}

fn failing(mask: bool, seen: &Seen) -> FastMCP {
    FastMCP::new("s")
        .mask_error_details(mask)
        .tool(failing_tool())
        .resource(failing_resource())
        .prompt(failing_prompt())
        .middleware(Observes(seen.clone()))
}

#[rstest]
#[case::masked(true, "the tool failed with an unexpected error")]
#[case::unmasked(false, "upstream refused")]
#[tokio::test]
async fn middleware_sees_a_tool_failure_as_an_error_with_its_cause(
    #[case] mask: bool,
    #[case] text: &str,
) {
    let seen = Seen::default();
    let client = Client::connect(&failing(mask, &seen)).await.unwrap();

    let result = client.call_tool_raw("fails", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (result.is_error, result.content, seen.take()),
        (
            Some(true),
            vec![ContentBlock::text(text)],
            vec!["upstream refused Some(ConnectionRefused)".to_owned()]
        )
    );
}

/// A request that fails, and the error the client receives, as text.
type Failing = for<'a> fn(&'a Client) -> BoxFuture<'a, String>;

fn read_fails(client: &Client) -> BoxFuture<'_, String> {
    let read = client.read_resource("file:///fails");
    read.map(|read| read.unwrap_err().to_string()).boxed()
}

fn get_fails(client: &Client) -> BoxFuture<'_, String> {
    let got = client.get_prompt("fails", json!({}));
    got.map(|got| got.unwrap_err().to_string()).boxed()
}

#[rstest]
#[case::resource(read_fails, "the resource failed with an unexpected error (-32603)")]
#[case::prompt(get_fails, "the prompt failed with an unexpected error (-32603)")]
#[tokio::test]
async fn middleware_sees_a_read_or_get_failure_with_its_cause(
    #[case] request: Failing,
    #[case] text: &str,
) {
    let seen = Seen::default();
    let client = Client::connect(&failing(true, &seen)).await.unwrap();

    let error = request(&client).await;
    client.close().await.unwrap();

    assert!(error.contains(text), "{error}");
    assert_eq!(seen.take(), ["upstream refused Some(ConnectionRefused)"]);
}

/// Runs a request again, at most three times, while it fails with a
/// refused connection, as Python's `RetryMiddleware` does.
struct Retries;

impl Middleware for Retries {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let mut outcome = next.run(message.clone()).await;
        for _ in 0..2 {
            let Err(error) = &outcome else { break };
            let cause = error
                .cause()
                .and_then(|cause| cause.downcast_ref::<io::Error>());
            if cause.map(io::Error::kind) != Some(io::ErrorKind::ConnectionRefused) {
                break;
            }
            outcome = next.run(message.clone()).await;
        }
        outcome
    }
}

#[tokio::test]
async fn a_middleware_can_retry_a_tool_that_failed() {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let flaky = tools::Tool::new("flaky", move |_: Context, _: JsonObject| {
        let call = counted.fetch_add(1, Ordering::SeqCst);
        async move {
            if call == 0 {
                Err(refused())
            } else {
                Ok("worked")
            }
        }
    });
    let client = Client::connect(&FastMCP::new("s").tool(flaky).middleware(Retries))
        .await
        .unwrap();

    let result = client.call_tool_raw("flaky", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (result.content, calls.load(Ordering::SeqCst)),
        (vec![ContentBlock::text("worked")], 2)
    );
}

fn needs_code() -> Prompt {
    Prompt::new("needs", |_: Context, arguments: Arguments| async move {
        arguments.get::<String>("code")
    })
}

fn calls_unknown(client: &Client) -> BoxFuture<'_, String> {
    let called = client.call_tool("missing", json!({}));
    called.map(|called| called.unwrap_err().to_string()).boxed()
}

fn gets_without_argument(client: &Client) -> BoxFuture<'_, String> {
    let got = client.get_prompt("needs", json!({}));
    got.map(|got| got.unwrap_err().to_string()).boxed()
}

fn reads_unknown(client: &Client) -> BoxFuture<'_, String> {
    let read = client.read_resource("file:///missing");
    read.map(|read| read.unwrap_err().to_string()).boxed()
}

#[rstest]
#[case::unknown_tool(calls_unknown, "unknown tool: missing (-32602)")]
#[case::missing_prompt_argument(
    gets_without_argument,
    r#"invalid arguments: "code" is required (-32602)"#
)]
#[case::unknown_resource(reads_unknown, "unknown resource: file:///missing (-32602)")]
#[tokio::test]
async fn protocol_errors_pass_masking_unchanged(#[case] request: Failing, #[case] text: &str) {
    let seen = Seen::default();
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .prompt(needs_code())
        .middleware(Observes(seen.clone()));
    let client = Client::connect(&mcp).await.unwrap();

    let error = request(&client).await;
    client.close().await.unwrap();

    assert!(error.contains(text), "{error}");
}

/// Fails every request the way `failure` says, in `on_request`.
struct Fails(fn() -> Result<(), RequestError>);

impl Middleware for Fails {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        (self.0)()?;
        next.run(message).await
    }
}

fn denied() -> Result<(), RequestError> {
    Err(RequestError::new("denied"))
}

fn unexpected() -> Result<(), RequestError> {
    Err(io::Error::other("the cache is down"))?
}

fn rmcp_error() -> Result<(), RequestError> {
    Err(ErrorData::invalid_request("not now", None))?
}

#[rstest]
#[case::message_in_a_list(denied, false, "denied (-32603)")]
#[case::unexpected_masked(
    unexpected,
    true,
    "the request failed with an unexpected error (-32603)"
)]
#[case::unexpected_unmasked(unexpected, false, "the cache is down (-32603)")]
#[case::rmcp_error_masked(rmcp_error, true, "not now (-32600)")]
#[tokio::test]
async fn a_list_that_middleware_fails_is_an_error(
    #[case] failure: fn() -> Result<(), RequestError>,
    #[case] mask: bool,
    #[case] text: &str,
) {
    let (_logs, _guard) = Logs::capture();
    let mcp = FastMCP::new("s").mask_error_details(mask);
    let client = Client::connect(&mcp).await.unwrap();
    let _ = mcp.clone().middleware(Fails(failure));

    let error = client.list_tools().await.unwrap_err().to_string();
    client.close().await.unwrap();

    assert!(error.contains(text), "{error}");
}

#[tokio::test]
async fn a_message_that_fails_a_call_is_an_error_result() {
    let mcp = FastMCP::new("s").tool(echo());
    let client = Client::connect(&mcp).await.unwrap();
    let _ = mcp.clone().middleware(Fails(denied));

    let result = client.call_tool_raw("echo", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (result.is_error, result.content),
        (Some(true), vec![ContentBlock::text("denied")])
    );
}

/// Turns any error into a protocol error of its own, as Python's
/// `ErrorHandlingMiddleware` does.
struct MapsErrors;

impl Middleware for MapsErrors {
    async fn on_message(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let reply = next.run(message).await;
        reply.map_err(|error| {
            let mapped = ProtocolError::internal(format!("Internal error: {error}"));
            RequestError::protocol(mapped.with_data(json!({ "mapped": true })))
        })
    }
}

#[tokio::test]
async fn a_generic_hook_can_replace_an_error() {
    let mcp = FastMCP::new("s")
        .tool(failing_tool())
        .middleware(MapsErrors);
    let client = Client::connect(&mcp).await.unwrap();

    let error = client.call_tool("fails", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert!(
        error
            .to_string()
            .contains("Internal error: upstream refused"),
        "{error}"
    );
}

/// Panics in its list hook.
struct Panics;

impl Middleware for Panics {
    async fn on_list_tools(
        &self,
        _: Context,
        _: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        tokio::task::yield_now().await;
        panic!("the middleware failed")
    }
}

#[tokio::test]
async fn a_hook_that_panics_fails_only_its_request() {
    let client = Client::connect(&FastMCP::new("s").tool(echo()).middleware(Panics))
        .await
        .unwrap();

    let listed = client.list_tools().await.unwrap_err().to_string();
    let called = client.call_tool("echo", json!({})).await;
    client.close().await.unwrap();

    assert!(listed.contains("-32603"), "{listed}");
    assert!(called.is_ok());
}

#[tokio::test]
async fn an_unexpected_error_is_logged_once() {
    let (logs, _guard) = Logs::capture();
    let seen = Seen::default();
    let client = Client::connect(&failing(true, &seen)).await.unwrap();

    client.call_tool_raw("fails", json!({})).await.unwrap();
    client.close().await.unwrap();

    let logged = logs
        .messages()
        .into_iter()
        .filter(|m| m.contains("unexpected"));
    assert_eq!(
        logged.collect::<Vec<_>>(),
        ["a tool failed with an unexpected error"]
    );
}

#[rstest]
#[case::message(RequestError::new("nope"), "nope", None)]
#[case::protocol(
    RequestError::protocol(ProtocolError::invalid_params("bad")),
    "bad (-32602)",
    Some(ProtocolError::invalid_params("bad"))
)]
#[case::rmcp(
    RequestError::from(ErrorData::invalid_params("bad", None)),
    "bad (-32602)",
    Some(ProtocolError::invalid_params("bad"))
)]
#[case::unexpected(RequestError::from(refused()), "upstream refused", None)]
fn an_error_shows_its_message(
    #[case] error: RequestError,
    #[case] text: &str,
    #[case] protocol: Option<ProtocolError>,
) {
    assert_eq!(
        (
            error.to_string(),
            format!("{error:?}"),
            error.as_protocol().cloned()
        ),
        (text.to_owned(), format!("RequestError({text:?})"), protocol)
    );
}

#[rstest]
#[case::tool(Subject::Tool, "a tool failed with an unexpected error")]
#[case::resource(Subject::Resource, "a resource failed with an unexpected error")]
#[case::prompt(Subject::Prompt, "a prompt failed with an unexpected error")]
#[case::request(Subject::Request, "a request failed with an unexpected error")]
fn an_unexpected_error_is_logged_for_its_subject(#[case] subject: Subject, #[case] log: &str) {
    let (logs, _guard) = Logs::capture();

    let error = RequestError::from(refused()).into_protocol(subject, true);

    assert_eq!(
        (error, logs.messages()),
        (
            ProtocolError::internal(subject.masked()),
            vec![log.to_owned()]
        )
    );
}

#[test]
fn a_protocol_error_in_a_call_stays_a_protocol_error() {
    let error = RequestError::protocol(ProtocolError::invalid_params("bad"));

    assert_eq!(
        format!("{:?}", error.tool_response(true)),
        format!(
            "{:?}",
            Err::<CallToolResponse, _>(ProtocolError::invalid_params("bad"))
        )
    );
}

/// An error whose text cannot be written.
#[derive(Debug)]
struct Unprintable;

impl std::fmt::Display for Unprintable {
    fn fmt(&self, _: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        panic!("the error cannot be shown")
    }
}

impl std::error::Error for Unprintable {}

#[tokio::test]
async fn an_error_that_panics_when_shown_is_an_internal_error() {
    let tool = tools::Tool::new("t", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(Unprintable.into())
    });
    let client = Client::connect(&FastMCP::new("s").mask_error_details(false).tool(tool))
        .await
        .unwrap();

    let called = tokio::time::timeout(
        Duration::from_secs(10),
        client.call_tool_raw("t", json!({})),
    );
    let error = called.await.unwrap().unwrap_err().to_string();
    client.close().await.unwrap();

    assert_eq!(
        error,
        "the server panicked while answering the request (-32603)"
    );
}
