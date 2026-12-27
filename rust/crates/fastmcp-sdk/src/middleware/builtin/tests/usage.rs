use std::{
    future::Future,
    sync::{Arc, Mutex},
    time::Duration,
};

use futures::FutureExt;
use rstest::rstest;
use serde_json::json;

use super::support::{Answers, authenticated, failing};
use crate::{
    AccessToken, CancellationToken, Context, FastMCP, ProtocolError,
    client::Client,
    middleware::{
        Middleware, Next, RequestError, ToolInjectionMiddleware, Usage, UsageMiddleware, UserId,
    },
    prompts::{Arguments, Prompt, PromptError},
    protocol::{CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock},
};

type Usages = Arc<Mutex<Vec<Usage>>>;

fn recording(user: UserId) -> (UsageMiddleware, Usages) {
    let usages = Usages::default();
    let sink = Arc::clone(&usages);
    let middleware = UsageMiddleware::new(
        move |_: &Context, usage: &Usage| {
            let mut usage = usage.clone();
            usage.duration = Duration::ZERO;
            sink.lock().unwrap().push(usage);
        },
        user,
    );
    (middleware, usages)
}

fn expected(method: &'static str, name: &str, error_type: &str, status_code: &str) -> Usage {
    Usage {
        method,
        name: name.to_owned(),
        duration: Duration::ZERO,
        error_type: error_type.to_owned(),
        status_code: status_code.to_owned(),
        user: String::new(),
        user_hashed: false,
    }
}

fn refused() -> std::io::Error {
    std::io::ErrorKind::ConnectionRefused.into()
}

fn server(middleware: UsageMiddleware) -> FastMCP {
    let failing_prompt = Prompt::new("failing", |_: Context, _: Arguments| async {
        Err::<String, PromptError>(refused().into())
    });
    FastMCP::new("s")
        .tool(super::support::echo())
        .tool(failing("fails", refused))
        .prompt(Prompt::new("greet", |_: Context, _: Arguments| async {
            "hi".to_owned()
        }))
        .prompt(failing_prompt)
        .middleware(middleware)
}

#[rstest]
#[case::success("echo", expected("tools/call", "echo", "", ""))]
#[case::failed_tool("fails", expected("tools/call", "fails", "tool_error", ""))]
#[case::unknown_tool_is_the_clients_mistake("nope", expected("tools/call", "", "", "-32602"))]
#[tokio::test]
async fn a_tool_call_is_reported_once(#[case] tool: &str, #[case] usage: Usage) {
    let (middleware, usages) = recording(UserId::Omit);
    let client = Client::connect(&server(middleware)).await.unwrap();

    let _ = client.call_tool_raw(tool, json!({})).await;
    client.close().await.unwrap();

    assert_eq!(*usages.lock().unwrap(), [usage]);
}

struct RejectsInjected;

impl Middleware for RejectsInjected {
    fn on_call_tool(
        &self,
        _: CallToolRequestParams,
        _: Context,
        _: Next<CallToolRequestParams, CallToolResponse>,
    ) -> impl Future<Output = Result<CallToolResponse, RequestError>> + Send {
        std::future::ready(Err(RequestError::protocol(ProtocolError::invalid_params(
            "rejected",
        ))))
    }
}

#[tokio::test]
async fn a_rejected_injected_tool_keeps_its_name_in_usage() {
    let (usage, usages) = recording(UserId::Omit);
    let mcp = FastMCP::new("s")
        .middleware(ToolInjectionMiddleware::new([super::support::echo()]))
        .middleware(usage)
        .middleware(RejectsInjected);
    let client = Client::connect(&mcp).await.unwrap();

    let error = client.call_tool_raw("echo", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert!(error.to_string().contains("-32602"), "{error}");
    assert_eq!(
        *usages.lock().unwrap(),
        [expected("tools/call", "echo", "", "-32602")]
    );
}

#[rstest]
#[case::success("greet", expected("prompts/get", "greet", "", ""))]
#[case::failed_prompt("failing", expected("prompts/get", "failing", "-32603", "-32603"))]
#[case::unknown_prompt("nope", expected("prompts/get", "", "", "-32602"))]
#[tokio::test]
async fn a_prompt_get_is_reported_once(#[case] prompt: &str, #[case] usage: Usage) {
    let (middleware, usages) = recording(UserId::Omit);
    let client = Client::connect(&server(middleware)).await.unwrap();

    let _ = client.get_prompt(prompt, json!({})).await;
    client.close().await.unwrap();

    assert_eq!(*usages.lock().unwrap(), [usage]);
}

/// Runs the usage middleware's `on_call_tool` on a context made from
/// `ctx`, with the rest of the chain answering `outcome`.
async fn report_call(
    ctx: Context,
    middleware: &UsageMiddleware,
    outcome: Result<CallToolResponse, &'static str>,
) {
    let next = Next::new(move |_, _| {
        let outcome = outcome.clone().map_err(RequestError::new);
        async move { outcome }.boxed()
    });
    let _ = middleware
        .on_call_tool(CallToolRequestParams::new("echo"), ctx, next)
        .await;
}

fn token(subject: Option<&str>) -> AccessToken {
    let mut token = AccessToken::new("secret", "client-1", []);
    token.subject = subject.map(str::to_owned);
    token
}

#[rstest]
#[case::hashed(
    UserId::hashed("salt"),
    Some(token(Some("alice"))),
    "dc663a1de92b83cd9b6522902cf9420e",
    true
)]
#[case::raw_prefers_the_subject(UserId::Raw, Some(token(Some("alice"))), "alice", false)]
#[case::raw_falls_back_to_the_client(UserId::Raw, Some(token(None)), "client-1", false)]
#[case::omitted(UserId::Omit, Some(token(Some("alice"))), "", false)]
#[case::no_token(UserId::Raw, None, "", false)]
#[tokio::test]
async fn the_user_is_reported_as_the_mode_says(
    #[case] mode: UserId,
    #[case] access_token: Option<AccessToken>,
    #[case] user: &str,
    #[case] hashed: bool,
) {
    let (middleware, usages) = recording(mode);
    let mcp = FastMCP::new("s");
    let ctx = authenticated(&mcp, CancellationToken::new(), access_token.as_ref());

    report_call(ctx, &middleware, Ok(CallToolResult::success(vec![]).into())).await;

    let usages = usages.lock().unwrap();
    assert_eq!(
        (usages[0].user.as_str(), usages[0].user_hashed),
        (user, hashed)
    );
}

#[tokio::test]
async fn a_token_with_no_identity_reports_no_user() {
    let (middleware, usages) = recording(UserId::Raw);
    let mcp = FastMCP::new("s");
    let anonymous = AccessToken::new("secret", "", []);
    let ctx = authenticated(&mcp, CancellationToken::new(), Some(&anonymous));

    report_call(ctx, &middleware, Ok(CallToolResult::success(vec![]).into())).await;

    assert_eq!(usages.lock().unwrap()[0].user, "");
}

#[tokio::test]
async fn a_cancelled_request_is_reported_as_cancelled() {
    let (middleware, usages) = recording(UserId::Omit);
    let mcp = FastMCP::new("s");
    let cancelled = CancellationToken::new();
    cancelled.cancel();
    let ctx = authenticated(&mcp, cancelled, None);

    report_call(ctx, &middleware, Err("aborted")).await;

    assert_eq!(usages.lock().unwrap()[0].error_type, "cancelled");
}

#[tokio::test]
async fn unwinding_a_middleware_skips_the_usage_recorder() {
    let (middleware, usages) = recording(UserId::Omit);
    let ctx = authenticated(&FastMCP::new("s"), CancellationToken::new(), None);
    let next = Next::new(|_, _| async { panic!("middleware panicked") }.boxed());
    let call = middleware.on_call_tool(CallToolRequestParams::new("echo"), ctx, next);

    let outcome = std::panic::AssertUnwindSafe(call).catch_unwind().await;

    assert!(outcome.is_err());
    assert!(usages.lock().unwrap().is_empty());
}

#[tokio::test]
async fn an_answer_from_inside_the_chain_is_reported_like_any_other() {
    let (middleware, usages) = recording(UserId::Omit);
    let answered = CallToolResult::error(vec![ContentBlock::text("x")]);
    let mcp = FastMCP::new("s")
        .tool(super::support::echo())
        .middleware(middleware)
        .middleware(Answers(answered.into()));
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool_raw("echo", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(usages.lock().unwrap()[0].error_type, "tool_error");
}

#[test]
#[should_panic(expected = "salt")]
fn a_hashed_user_id_needs_a_salt() {
    let _ = UserId::hashed("");
}

#[test]
fn the_salt_stays_out_of_debug_output() {
    assert_eq!(
        format!("{:?}", UserId::hashed("hunter2")),
        "Hashed(<redacted>)"
    );
}
