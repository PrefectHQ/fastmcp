use std::{
    io,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use futures::{FutureExt, future::BoxFuture};
use rstest::rstest;
use serde_json::json;
use tracing::Level;

use super::support::{Captured, detached};
use crate::{
    CancellationToken, Context, FastMCP, ProtocolError,
    client::Client,
    middleware::{
        Message, MessageNext, Middleware, Reply, RequestError, RetryMiddleware,
        builtin::retry::wait, is_transient, next::Continue,
    },
    protocol::JsonObject,
    tools::{Tool, ToolError},
};

/// An idempotent tool that fails with `kind` for its first `failures` calls
/// and then succeeds, and the count of its calls.
fn flaky(failures: usize, kind: io::ErrorKind) -> (Tool, Arc<AtomicUsize>) {
    let (tool, calls) = unannotated(failures, kind);
    (tool.idempotent(true), calls)
}

/// The same tool with no annotations.
fn unannotated(failures: usize, kind: io::ErrorKind) -> (Tool, Arc<AtomicUsize>) {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let tool = Tool::new("flaky", move |_: Context, _: JsonObject| {
        let call = counted.fetch_add(1, Ordering::SeqCst);
        async move {
            if call < failures {
                Err(ToolError::from(io::Error::new(kind, "upstream refused")))
            } else {
                Ok("done".to_owned())
            }
        }
    });
    (tool, calls)
}

fn fast() -> RetryMiddleware {
    RetryMiddleware::new()
}

/// Calls the tool and returns whether it succeeded.
async fn call(mcp: &FastMCP) -> bool {
    let client = Client::connect(mcp).await.unwrap();
    let result = client.call_tool_raw("flaky", json!({})).await;
    client.close().await.unwrap();
    result.is_ok_and(|result| result.is_error != Some(true))
}

#[tokio::test(start_paused = true)]
async fn a_transient_failure_is_retried_until_it_succeeds() {
    let (tool, calls) = flaky(2, io::ErrorKind::ConnectionRefused);
    let mcp = FastMCP::new("s").tool(tool).middleware(fast());

    let succeeded = call(&mcp).await;

    assert_eq!((succeeded, calls.load(Ordering::SeqCst)), (true, 3));
}

#[rstest]
#[case::unannotated(|tool: Tool| tool, None, 1)]
#[case::not_idempotent(|tool: Tool| tool.idempotent(false), None, 1)]
#[case::idempotent(|tool: Tool| tool.idempotent(true), None, 2)]
#[case::read_only(|tool: Tool| tool.read_only(true), None, 2)]
#[case::retry_if_decides_for_an_unannotated_tool(
    |tool: Tool| tool,
    Some(RetryMiddleware::new().retry_if(|_| true)),
    2
)]
#[tokio::test(start_paused = true)]
async fn a_tool_call_is_retried_by_default_only_for_a_safe_tool(
    #[case] mark: fn(Tool) -> Tool,
    #[case] retry: Option<RetryMiddleware>,
    #[case] expected_calls: usize,
) {
    let (tool, calls) = unannotated(1, io::ErrorKind::ConnectionReset);
    let mcp = FastMCP::new("s")
        .tool(mark(tool))
        .middleware(retry.unwrap_or_default());

    call(&mcp).await;

    assert_eq!(calls.load(Ordering::SeqCst), expected_calls);
}

#[tokio::test(start_paused = true)]
async fn the_default_retries_other_methods_whatever_their_annotations() {
    assert_eq!(runs_of("resources/read", None, false).await, 4);
}

#[tokio::test(start_paused = true)]
async fn the_retries_are_logged_with_their_delays() {
    let (captured, _guard) = Captured::start();
    let (tool, _) = flaky(2, io::ErrorKind::ConnectionRefused);
    let mcp = FastMCP::new("s").tool(tool).middleware(fast());

    call(&mcp).await;

    assert_eq!(
        captured.events(),
        [
            (
                Level::WARN,
                "Request tools/call failed (attempt 1/4): upstream refused. Retrying in 1.0s..."
                    .to_owned()
            ),
            (
                Level::WARN,
                "Request tools/call failed (attempt 2/4): upstream refused. Retrying in 2.0s..."
                    .to_owned()
            ),
        ]
    );
}

#[tokio::test(start_paused = true)]
async fn a_masking_server_logs_no_error_text() {
    let (captured, _guard) = Captured::start();
    let (tool, _) = flaky(1, io::ErrorKind::ConnectionRefused);
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .tool(tool)
        .middleware(fast());

    call(&mcp).await;

    assert_eq!(
        captured.messages(),
        ["Request tools/call failed (attempt 1/4): (details hidden). Retrying in 1.0s..."]
    );
}

#[tokio::test(start_paused = true)]
async fn error_details_shows_the_text_of_a_masked_error() {
    let (captured, _guard) = Captured::start();
    let (tool, _) = flaky(1, io::ErrorKind::ConnectionRefused);
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .tool(tool)
        .middleware(fast().error_details(true));

    call(&mcp).await;

    assert_eq!(
        captured.messages(),
        ["Request tools/call failed (attempt 1/4): upstream refused. Retrying in 1.0s..."]
    );
}

#[tokio::test(start_paused = true)]
async fn the_last_error_comes_back_after_the_retries_run_out() {
    let (tool, calls) = flaky(usize::MAX, io::ErrorKind::TimedOut);
    let mcp = FastMCP::new("s")
        .tool(tool)
        .middleware(fast().max_retries(2));

    let succeeded = call(&mcp).await;

    assert_eq!((succeeded, calls.load(Ordering::SeqCst)), (false, 3));
}

#[tokio::test(start_paused = true)]
async fn an_error_that_is_not_transient_is_not_retried() {
    let (tool, calls) = flaky(usize::MAX, io::ErrorKind::InvalidData);
    let mcp = FastMCP::new("s").tool(tool).middleware(fast());

    let succeeded = call(&mcp).await;

    assert_eq!((succeeded, calls.load(Ordering::SeqCst)), (false, 1));
}

#[tokio::test(start_paused = true)]
async fn retry_if_chooses_which_errors_to_retry() {
    let (tool, calls) = flaky(1, io::ErrorKind::InvalidData);
    let retry = fast().retry_if(|error| error.to_string() == "upstream refused");
    let mcp = FastMCP::new("s").tool(tool).middleware(retry);

    let succeeded = call(&mcp).await;

    assert_eq!((succeeded, calls.load(Ordering::SeqCst)), (true, 2));
}

#[tokio::test(start_paused = true)]
async fn the_delay_between_attempts_follows_the_settings() {
    let (tool, _) = flaky(2, io::ErrorKind::TimedOut);
    let retry = fast()
        .base_delay(Duration::from_millis(100))
        .backoff_multiplier(3.0)
        .max_delay(Duration::from_millis(200));
    let mcp = FastMCP::new("s").tool(tool).middleware(retry);
    let began = tokio::time::Instant::now();

    call(&mcp).await;

    assert_eq!(began.elapsed(), Duration::from_millis(300));
}

/// The rest of a chain that fails with a timeout each time, counts its
/// runs, and cancels `token` `cancel_after` into its first run.
struct Fails {
    runs: Arc<AtomicUsize>,
    token: CancellationToken,
    cancel_after: Option<Duration>,
}

impl Continue for Fails {
    fn run(&self, _: Message) -> BoxFuture<'static, Result<Reply, RequestError>> {
        if self.runs.fetch_add(1, Ordering::SeqCst) == 0 {
            let token = self.token.clone();
            let after = self.cancel_after;
            tokio::spawn(async move {
                if let Some(after) = after {
                    tokio::time::sleep(after).await;
                    token.cancel();
                }
            });
        }
        async { Err(io::Error::from(io::ErrorKind::TimedOut).into()) }.boxed()
    }
}

/// How many times the retry middleware runs a chain that always fails with
/// a timeout, for a request of `method`.  The request is cancelled before
/// the first run when `cancelled_first`, and `cancel_after` into it.
async fn runs_of(
    method: &'static str,
    cancel_after: Option<Duration>,
    cancelled_first: bool,
) -> usize {
    let mcp = FastMCP::new("s");
    let token = CancellationToken::new();
    if cancelled_first {
        token.cancel();
    }
    let ctx = detached(&mcp, token.clone());
    let runs = Arc::new(AtomicUsize::new(0));
    let next = MessageNext(Arc::new(Fails {
        runs: Arc::clone(&runs),
        token,
        cancel_after,
    }));
    let message = Message::new(method, Some(ctx), Box::new(json!({})));

    let outcome = RetryMiddleware::new().on_request(message, next).await;

    assert!(outcome.is_err());
    runs.load(Ordering::SeqCst)
}

#[rstest]
#[case::before_the_first_attempt_ends(None, true)]
#[case::during_the_wait(Some(Duration::from_millis(500)), false)]
#[tokio::test(start_paused = true)]
async fn a_cancelled_request_is_not_retried(
    #[case] cancel_after: Option<Duration>,
    #[case] cancelled_first: bool,
) {
    assert_eq!(
        runs_of("resources/read", cancel_after, cancelled_first).await,
        1
    );
}

#[tokio::test(start_paused = true)]
async fn a_message_with_no_request_waits_out_the_delay() {
    let began = tokio::time::Instant::now();

    let waited = wait(None, Duration::from_secs(5)).await;

    assert_eq!((waited, began.elapsed()), (true, Duration::from_secs(5)));
}

#[rstest]
#[case::first(0, 1.0, 60.0, 1.0)]
#[case::second(1, 1.0, 60.0, 2.0)]
#[case::third(2, 1.0, 60.0, 4.0)]
#[case::capped(10, 1.0, 60.0, 60.0)]
#[case::overflow_is_capped(5000, 1.0, 60.0, 60.0)]
#[case::zero_times_infinity_is_capped(5000, 0.0, 60.0, 60.0)]
fn the_delay_grows_to_the_cap(
    #[case] attempt: u32,
    #[case] base: f64,
    #[case] max: f64,
    #[case] seconds: f64,
) {
    let retry = fast()
        .base_delay(Duration::from_secs_f64(base))
        .max_delay(Duration::from_secs_f64(max));

    assert_eq!(retry.delay(attempt), Duration::from_secs_f64(seconds));
}

#[test]
#[should_panic(expected = "backoff multiplier")]
fn a_negative_multiplier_is_refused() {
    let _ = fast().backoff_multiplier(-1.0);
}

fn io_error(kind: io::ErrorKind) -> RequestError {
    io::Error::new(kind, "x").into()
}

#[rstest]
#[case::reset(io_error(io::ErrorKind::ConnectionReset), true)]
#[case::refused(io_error(io::ErrorKind::ConnectionRefused), true)]
#[case::aborted(io_error(io::ErrorKind::ConnectionAborted), true)]
#[case::broken_pipe(io_error(io::ErrorKind::BrokenPipe), true)]
#[case::timed_out(io_error(io::ErrorKind::TimedOut), true)]
#[case::not_found(io_error(io::ErrorKind::NotFound), false)]
#[case::message(RequestError::new("x"), false)]
#[case::protocol(RequestError::protocol(ProtocolError::internal("x")), false)]
#[case::json(serde_json::from_str::<i32>("x").unwrap_err().into(), false)]
fn only_timeouts_and_dropped_connections_are_transient(
    #[case] error: RequestError,
    #[case] transient: bool,
) {
    assert_eq!(is_transient(&error), transient);
}

#[tokio::test]
async fn an_elapsed_timeout_is_transient() {
    let elapsed = tokio::time::timeout(Duration::ZERO, std::future::pending::<()>())
        .await
        .unwrap_err();

    assert!(is_transient(&elapsed.into()));
}

#[derive(Debug)]
struct Wrapper(io::Error);

impl std::fmt::Display for Wrapper {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("wrapped")
    }
}

impl std::error::Error for Wrapper {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        Some(&self.0)
    }
}

#[test]
fn a_connection_error_is_found_under_the_error_that_wraps_it() {
    let error = RequestError::from(Wrapper(io::ErrorKind::ConnectionReset.into()));

    assert!(is_transient(&error));
}
