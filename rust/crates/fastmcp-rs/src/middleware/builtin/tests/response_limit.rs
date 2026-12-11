use std::sync::{Arc, Mutex};

use rstest::rstest;
use serde_json::json;

use super::support::{Answers, Captured};
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError, ResponseLimitingMiddleware},
    protocol::{
        CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, InputRequiredResult,
        JsonObject,
    },
    tools::{Json, Tool},
};

fn text_tool(name: &'static str, text: &'static str, repeat: usize) -> Tool {
    Tool::new(name, move |_: Context, _: JsonObject| async move {
        text.repeat(repeat)
    })
}

async fn call(mcp: &FastMCP, tool: &str) -> CallToolResult {
    let client = Client::connect(mcp).await.unwrap();
    let result = client.call_tool_raw(tool, json!({})).await.unwrap();
    client.close().await.unwrap();
    result
}

fn only_text(result: &CallToolResult) -> String {
    assert_eq!(result.content.len(), 1);
    result.content[0].as_text().unwrap().text.clone()
}

/// The size of the result before the server adds its identity to `_meta`,
/// which is what the middleware measures.
fn size(result: &CallToolResult) -> usize {
    let mut result = result.clone();
    if let Some(meta) = &mut result.meta {
        meta.0.remove("io.modelcontextprotocol/serverInfo");
        if meta.0.is_empty() {
            result.meta = None;
        }
    }
    serde_json::to_vec(&result).unwrap().len()
}

#[tokio::test]
async fn a_result_over_the_limit_is_cut_to_exactly_the_limit() {
    let mcp = FastMCP::new("s")
        .tool(text_tool("big", "a", 5000))
        .middleware(ResponseLimitingMiddleware::new().max_size(300));

    let result = call(&mcp, "big").await;

    let text = only_text(&result);
    assert_eq!(
        (
            size(&result),
            text.ends_with("\n\n[Response truncated due to size limit]")
        ),
        (300, true)
    );
}

#[tokio::test]
async fn a_multibyte_result_is_cut_between_characters() {
    let mcp = FastMCP::new("s")
        .tool(text_tool("big", "é", 5000))
        .middleware(ResponseLimitingMiddleware::new().max_size(300));

    let result = call(&mcp, "big").await;

    // Each é takes two bytes, so the prefix leaves the result a byte short.
    assert!(
        size(&result) <= 300 && size(&result) >= 299,
        "{}",
        size(&result)
    );
}

#[tokio::test]
async fn a_result_within_the_limit_is_untouched() {
    let mcp = FastMCP::new("s")
        .tool(text_tool("small", "a", 10))
        .middleware(ResponseLimitingMiddleware::new());

    let result = call(&mcp, "small").await;

    assert_eq!(only_text(&result), "a".repeat(10));
}

#[tokio::test]
async fn only_the_named_tools_are_limited() {
    let mcp = FastMCP::new("s")
        .tool(text_tool("big", "a", 5000))
        .tool(text_tool("other", "a", 5000))
        .middleware(
            ResponseLimitingMiddleware::new()
                .max_size(300)
                .tools(["big"]),
        );

    let (big, other) = (call(&mcp, "big").await, call(&mcp, "other").await);

    assert_eq!((size(&big), only_text(&other).len()), (300, 5000));
}

#[tokio::test]
async fn the_suffix_is_chosen_and_the_cut_is_logged() {
    let (captured, _guard) = Captured::start();
    let mcp = FastMCP::new("s")
        .tool(text_tool("big", "a", 5000))
        .middleware(
            ResponseLimitingMiddleware::new()
                .max_size(300)
                .truncation_suffix("<cut>"),
        );

    let result = call(&mcp, "big").await;

    assert_eq!(
        (
            only_text(&result).ends_with("<cut>"),
            captured.messages().len()
        ),
        (true, 1)
    );
}

#[tokio::test]
async fn a_limit_too_small_for_the_suffix_leaves_only_the_suffix() {
    let mcp = FastMCP::new("s")
        .tool(text_tool("big", "a", 5000))
        .middleware(
            ResponseLimitingMiddleware::new()
                .max_size(10)
                .truncation_suffix("<cut>"),
        );

    let result = call(&mcp, "big").await;

    assert_eq!(only_text(&result), "<cut>");
}

#[tokio::test]
async fn a_result_with_no_text_is_cut_from_its_json() {
    let mut original = CallToolResult::success(vec![]);
    original.structured_content = Some(json!({ "n": "x".repeat(5000) }));
    let mcp = FastMCP::new("s")
        .tool(text_tool("t", "a", 1))
        .middleware(ResponseLimitingMiddleware::new().max_size(300))
        .middleware(Answers(original.into()));

    let result = call(&mcp, "t").await;

    assert_eq!(
        (
            size(&result),
            only_text(&result).contains(r#""structuredContent""#)
        ),
        (300, true)
    );
}

#[tokio::test]
async fn the_cut_result_keeps_its_meta_and_error_flag() {
    let mut original = CallToolResult::error(vec![ContentBlock::text("x".repeat(5000))]);
    original.meta = serde_json::from_value(json!({ "k": "v" })).unwrap();
    let mcp = FastMCP::new("s")
        .tool(text_tool("t", "a", 1))
        .middleware(ResponseLimitingMiddleware::new().max_size(300))
        .middleware(Answers(original.into()));

    let result = call(&mcp, "t").await;

    assert_eq!(
        (result.is_error, result.meta.unwrap().0.get("k").cloned()),
        (Some(true), Some(json!("v")))
    );
}

/// Records what the chain below it answered, as the limiter left it.
struct Observes(Arc<Mutex<Vec<CallToolResponse>>>);

impl Middleware for Observes {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let response = next.run(params, ctx).await?;
        self.0.lock().unwrap().push(response.clone());
        Ok(response)
    }
}

#[tokio::test]
async fn a_response_that_asks_for_input_is_left_alone() {
    let response =
        CallToolResponse::from(InputRequiredResult::from_request_state("s".repeat(5000)));
    let seen = Arc::new(Mutex::new(Vec::new()));
    let mcp = FastMCP::new("s")
        .tool(text_tool("t", "a", 1))
        .middleware(Observes(Arc::clone(&seen)))
        .middleware(ResponseLimitingMiddleware::new().max_size(300))
        .middleware(Answers(response));
    let client = Client::connect(&mcp).await.unwrap();

    let _ = client.call_tool_raw("t", json!({})).await;
    client.close().await.unwrap();

    let seen = seen.lock().unwrap();
    // The client answers an input request by calling again, so there may
    // be more than one.
    assert!(
        !seen.is_empty()
            && seen
                .iter()
                .all(|response| matches!(response, CallToolResponse::InputRequired(_)))
    );
}

#[rstest]
#[case::all_tools(None, vec![false, false])]
#[case::named_tools(Some(vec!["typed"]), vec![false, true])]
#[tokio::test]
async fn the_output_schema_of_a_limited_tool_is_hidden(
    #[case] limited: Option<Vec<&'static str>>,
    #[case] has_schema: Vec<bool>,
) {
    let typed = Tool::new("typed", |_: Context, _: JsonObject| async {
        Json(JsonObject::from_iter([("a".to_owned(), json!(1))]))
    });
    let typed_too = Tool::new("typed_too", |_: Context, _: JsonObject| async {
        Json(JsonObject::from_iter([("a".to_owned(), json!(1))]))
    });
    let middleware = match limited {
        Some(names) => ResponseLimitingMiddleware::new().tools(names),
        None => ResponseLimitingMiddleware::new(),
    };
    let mcp = FastMCP::new("s")
        .tool(typed)
        .tool(typed_too)
        .middleware(middleware);
    let client = Client::connect(&mcp).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let schemas: Vec<bool> = tools
        .iter()
        .map(|tool| tool.output_schema.is_some())
        .collect();
    assert_eq!(schemas, has_schema);
}

#[test]
#[should_panic(expected = "max_size must be positive")]
fn a_zero_limit_is_refused() {
    let _ = ResponseLimitingMiddleware::new().max_size(0);
}
