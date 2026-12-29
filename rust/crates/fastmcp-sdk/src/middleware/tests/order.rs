//! The order hooks run in, and what a hook can do with the request.

use std::sync::{
    Arc,
    atomic::{AtomicUsize, Ordering},
};

use serde_json::json;

use super::{Recorder, Seen, echo, echoed, server};
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{Message, MessageNext, Middleware, Next, Reply, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, JsonObject},
    tools::{Json, Tool},
};

#[tokio::test]
async fn the_first_middleware_added_runs_outermost() {
    let seen = Seen::default();
    let mcp = server(Recorder::new("a", &seen)).middleware(Recorder::new("b", &seen));
    let client = Client::connect(&mcp).await.unwrap();
    seen.take();

    client.call_tool("echo", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        seen.take(),
        [
            "a message",
            "a request",
            "a call_tool",
            "b message",
            "b request",
            "b call_tool",
            "b message out",
            "a message out"
        ]
    );
}

#[tokio::test]
async fn a_middleware_added_while_serving_runs_on_later_requests() {
    let seen = Seen::default();
    let mcp = FastMCP::new("s").tool(echo());
    let client = Client::connect(&mcp).await.unwrap();

    let _ = mcp.clone().middleware(Recorder::new("late", &seen));
    client.call_tool("echo", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert!(seen.take().contains(&"late call_tool".to_owned()));
}

/// Answers every call itself, and counts the calls that reach the tool.
struct Answers;

impl Middleware for Answers {
    fn on_call_tool(
        &self,
        _: CallToolRequestParams,
        _: Context,
        _: Next<CallToolRequestParams, CallToolResponse>,
    ) -> impl Future<Output = Result<CallToolResponse, RequestError>> + Send {
        let text = ContentBlock::text("from the middleware");
        std::future::ready(Ok(CallToolResult::success(vec![text]).into()))
    }
}

#[tokio::test]
async fn a_hook_can_answer_without_running_the_tool() {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let tool = Tool::new("t", move |_: Context, _: JsonObject| {
        counted.fetch_add(1, Ordering::SeqCst);
        async {}
    });
    let client = Client::connect(&FastMCP::new("s").tool(tool).middleware(Answers))
        .await
        .unwrap();

    let result = client.call_tool_raw("t", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (result.content, calls.load(Ordering::SeqCst)),
        (vec![ContentBlock::text("from the middleware")], 0)
    );
}

/// Adds an argument before the call and a value to the result after it.
struct Rewrites;

impl Middleware for Rewrites {
    async fn on_call_tool(
        &self,
        mut params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let arguments = params.arguments.get_or_insert_default();
        arguments.insert("added".to_owned(), json!(true));
        let response = next.run(params, ctx).await?;
        let CallToolResponse::Complete(mut result) = response else {
            return Ok(response);
        };
        result.content.push(ContentBlock::text("rewritten"));
        Ok(result.into())
    }
}

#[tokio::test]
async fn a_hook_can_change_the_request_and_the_result() {
    let client = Client::connect(&server(Rewrites)).await.unwrap();

    let result = client
        .call_tool_raw("echo", json!({ "n": 1 }))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (echoed(&result), result.content.last().cloned()),
        (
            json!({ "n": 1, "added": true }),
            Some(ContentBlock::text("rewritten"))
        )
    );
}

/// Runs every request twice, as a retry does after a failure.
struct Twice;

impl Middleware for Twice {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let _ = next.run(message.clone()).await;
        next.run(message).await
    }
}

#[tokio::test]
async fn a_generic_hook_can_run_the_rest_again() {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let tool = Tool::new("count", move |_: Context, _: JsonObject| {
        let call = counted.fetch_add(1, Ordering::SeqCst) + 1;
        async move { Json(json!({ "call": call })) }
    });
    let client = Client::connect(&FastMCP::new("s").tool(tool).middleware(Twice))
        .await
        .unwrap();

    let result = client.call_tool_raw("count", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(echoed(&result), json!({ "call": 2 }));
}
