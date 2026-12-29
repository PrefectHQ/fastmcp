//! Every leg of a client input exchange belongs to one request.
use super::{
    Arguments, CacheMethod, Client, Context, FastMCP, JsonObject, Params, Prompt, Resource,
    ResponseCachingMiddleware, Tool, json,
};
use fastmcp::{
    prompts::PromptError,
    protocol::{ElicitResult, ElicitationAction},
    resources::ResourceError,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;

#[derive(Deserialize, JsonSchema)]
struct Form {
    _ready: bool,
}

#[tokio::test]
async fn neither_requests_for_input_nor_their_continuations_are_cached() {
    let cache = ResponseCachingMiddleware::new();
    let tool = Tool::new("ask", |ctx: Context, _: JsonObject| async move {
        ctx.elicit::<Form>("input", "Ready?")?;
        Ok::<_, ToolError>("ok")
    });
    let resource = Resource::new("data://ask", |ctx: Context, _: Params| async move {
        ctx.elicit::<Form>("input", "Ready?")?;
        Ok::<_, ResourceError>("ok")
    })
    .unwrap();
    let prompt = Prompt::new("ask", |ctx: Context, _: Arguments| async move {
        ctx.elicit::<Form>("input", "Ready?")?;
        Ok::<_, PromptError>("ok")
    });
    let server = FastMCP::new("s")
        .tool(tool)
        .resource(resource)
        .prompt(prompt)
        .middleware(cache.clone());
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({"_ready": true}))
        })
        .connect(&server)
        .await
        .unwrap();
    client.call_tool("ask", json!({})).await.unwrap();
    client.get_prompt("ask", json!({})).await.unwrap();
    client.read_resource("data://ask").await.unwrap();
    assert_eq!(cache.statistics(CacheMethod::CallTool).puts, 0);
    assert_eq!(cache.statistics(CacheMethod::GetPrompt).puts, 0);
    assert_eq!(cache.statistics(CacheMethod::ReadResource).puts, 0);
    client.close().await.unwrap();
}

#[tokio::test]
async fn masked_failures_are_not_kept_as_successes() {
    let cache = ResponseCachingMiddleware::new();
    let tool = Tool::new("fail", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(std::io::Error::other("private").into())
    });
    let server = FastMCP::new("s")
        .mask_error_details(true)
        .tool(tool)
        .middleware(cache.clone());
    let client = Client::connect(&server).await.unwrap();
    let result = client.call_tool_raw("fail", json!({})).await.unwrap();
    assert_eq!(result.is_error, Some(true));
    assert!(!json!(result).to_string().contains("private"));
    assert_eq!(cache.statistics(CacheMethod::CallTool).puts, 0);
    client.close().await.unwrap();
}
