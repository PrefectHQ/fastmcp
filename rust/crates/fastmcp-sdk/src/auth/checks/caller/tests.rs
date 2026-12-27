//! A tool runs only for a caller its checks allow, checked on the copy that
//! runs, and a handler's lookups and in-process calls see the server as
//! its caller does.

use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

use crate::{
    Context, FastMCP, ServerHandle,
    auth::{AuthCheck, AuthMiddleware, require_scopes, restrict_tag},
    client::Client,
    extension::{ServerExtension, ToolCallNext},
    middleware::RequestError,
    prompts::{Arguments, Prompt},
    protocol::{CallToolRequestParams, CallToolResponse},
    resources::{Params, Resource},
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn admin() -> AuthCheck {
    require_scopes(["admin"])
}

fn tool(name: &str, says: &'static str) -> Tool {
    Tool::new(name, move |_: Context, _: Empty| async move { says })
}

/// An interceptor that changes the server between the check of a
/// `tools/call` and the run of its tool, which is where a registration
/// from another task can land.
struct Swap(fn(&ServerHandle));

impl ServerExtension for Swap {
    fn identifier(&self) -> &'static str {
        "test.example/swap"
    }

    async fn intercept_tool_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: ToolCallNext,
    ) -> Result<CallToolResponse, RequestError> {
        (self.0)(ctx.server());
        next.run(params, ctx).await
    }
}

#[rstest]
#[case::guarded_tool_added_under_a_free_name(
    FastMCP::new("s"),
    |h: &ServerHandle| h.add_tool(tool("t", "guarded").auth(admin())).unwrap(),
)]
#[case::open_tool_replaced_by_a_guarded_one(
    FastMCP::new("s").tool(tool("t", "open")),
    |h: &ServerHandle| h.add_tool(tool("t", "guarded").auth(admin())).unwrap(),
)]
#[case::open_tool_replaced_by_one_auth_middleware_denies(
    FastMCP::new("s").middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"]))).tool(tool("t", "open")),
    |h: &ServerHandle| h.add_tool(tool("t", "guarded").tags(["admin"])).unwrap(),
)]
#[tokio::test]
async fn a_tool_swapped_in_after_the_check_does_not_run(
    #[case] mcp: FastMCP,
    #[case] swap: fn(&ServerHandle),
) {
    let mcp = mcp.extension(Swap(swap));
    let client = Client::connect(&mcp).await.unwrap();

    let error = client.call_tool_raw("t", json!({})).await.unwrap_err();

    assert!(error.to_string().contains("unknown tool: t"), "{error}");
    client.close().await.unwrap();
}

/// A server with one hidden component of each kind, and a tool, `relay`,
/// that reports what a handler finds of them.
fn relaying() -> FastMCP {
    let relay = Tool::new("relay", |ctx: Context, _: Empty| async move {
        let server = ctx.server();
        let call = server.call_tool(CallToolRequestParams::new("secret"), ctx.clone());
        let found = [
            server.get_tool("secret").is_some(),
            server.get_prompt("secret").is_some(),
            server.get_resource("notes://secret").is_some(),
            server.get_resource_template("notes://1").is_some(),
            call.await.is_ok(),
        ];
        format!("{found:?}")
    });
    let template = Resource::new("notes://{id}", |_: Context, _: Params| async { "t" });
    let fixed = Resource::new("notes://secret", |_: Context, _: Params| async { "s" });
    FastMCP::new("s")
        .tool(relay)
        .tool(tool("secret", "secret ran").auth(admin()))
        .prompt(Prompt::new("secret", |_: Context, _: Arguments| async { "hi" }).auth(admin()))
        .resource(fixed.unwrap().auth(admin()))
        .resource(template.unwrap().auth(admin()))
}

#[tokio::test]
async fn inside_a_request_lookups_and_calls_see_what_the_caller_sees() {
    let mcp = relaying();
    let client = Client::connect(&mcp).await.unwrap();

    let result = client.call_tool("relay", json!({})).await.unwrap();

    assert_eq!(result.text(), Some("[false, false, false, false, false]"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn outside_any_request_lookups_find_every_component() {
    let handle = relaying().handle();

    let found = [
        handle.get_tool("secret").is_some(),
        handle.get_prompt("secret").is_some(),
        handle.get_resource("notes://secret").is_some(),
        handle.get_resource_template("notes://1").is_some(),
    ];

    assert_eq!(found, [true; 4]);
}

#[tokio::test]
async fn over_stdio_lookups_and_calls_find_every_component() {
    let client = Client::connect(super::super::tests::Stdio(relaying()))
        .await
        .unwrap();

    let result = client.call_tool("relay", json!({})).await.unwrap();

    assert_eq!(result.text(), Some("[true, true, true, true, true]"));
    client.close().await.unwrap();
}
