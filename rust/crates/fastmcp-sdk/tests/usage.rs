//! Usage reporting through the public client and middleware API.

#![expect(clippy::panic, reason = "the test exercises a panic in middleware")]

use std::sync::{
    Arc,
    atomic::{AtomicUsize, Ordering},
};

use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError, Usage, UsageMiddleware, UserId},
    protocol::{CallToolRequestParams, CallToolResponse, JsonObject},
    tools::Tool,
};
use serde_json::json;

struct PanicsAfterUsage;

impl Middleware for PanicsAfterUsage {
    async fn on_call_tool(
        &self,
        _: CallToolRequestParams,
        _: Context,
        _: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        tokio::task::yield_now().await;
        panic!("the middleware panicked");
    }
}

#[tokio::test]
async fn panicking_middleware_does_not_report_an_incomplete_call_as_usage() {
    let count = Arc::new(AtomicUsize::new(0));
    let reported = Arc::clone(&count);
    let usage = UsageMiddleware::new(
        move |_: &Context, _: &Usage| {
            reported.fetch_add(1, Ordering::SeqCst);
        },
        UserId::Omit,
    );
    let server = FastMCP::new("s")
        .tool(Tool::new("boom", |_: Context, _: JsonObject| async {
            "unreachable"
        }))
        .middleware(usage)
        .middleware(PanicsAfterUsage);
    let client = Client::connect(&server).await.unwrap();

    let error = client.call_tool_raw("boom", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert!(error.to_string().contains("-32603"), "{error}");
    assert_eq!(count.load(Ordering::SeqCst), 0);
}
