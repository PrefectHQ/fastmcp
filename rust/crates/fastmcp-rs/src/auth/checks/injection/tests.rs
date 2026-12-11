//! An injected tool passes the same checks as a registered one, wherever
//! the `AuthMiddleware` sits.

use rstest::rstest;
use serde_json::json;

use crate::{
    Context, FastMCP,
    auth::{AuthMiddleware, require_scopes, restrict_tag},
    client::Client,
    middleware::{Access, InjectedTool, ToolInjectionMiddleware},
    protocol::JsonObject,
    tools::Tool,
};

fn answering(answer: &'static str) -> Tool {
    Tool::new("t", move |_: Context, _: JsonObject| async move { answer })
}

/// Where the server's `AuthMiddleware` sits, next to the injector.
#[derive(Clone, Copy)]
enum Layer {
    Absent,
    BeforeInjector,
    AfterInjector,
}

/// A server with a registered, open tool `t` and an injector that injects
/// `injected` under the same name, with an `AuthMiddleware` that denies
/// tools tagged `admin` to a caller without that scope.
fn server(layer: Layer, injected: InjectedTool) -> FastMCP {
    let auth = || AuthMiddleware::new(restrict_tag("admin", ["admin"]));
    let mut mcp = FastMCP::new("s").tool(answering("registered"));
    if matches!(layer, Layer::BeforeInjector) {
        mcp = mcp.middleware(auth());
    }
    mcp = mcp.middleware(ToolInjectionMiddleware::new([injected]));
    if matches!(layer, Layer::AfterInjector) {
        mcp = mcp.middleware(auth());
    }
    mcp
}

/// Whether the caller sees `t` listed, and the text of a call to it: an
/// error when the result is one.
async fn list_and_call(mcp: &FastMCP) -> (bool, Result<String, String>) {
    let client = Client::connect(mcp).await.unwrap();
    let listed = client.list_tools().await.unwrap();
    let listed = listed.iter().any(|tool| tool.name == "t");
    let result = client.call_tool_raw("t", json!({})).await.unwrap();
    let text = result.content[0].as_text().unwrap().text.clone();
    client.close().await.unwrap();
    let called = if result.is_error == Some(true) {
        Err(text)
    } else {
        Ok(text)
    };
    (listed, called)
}

/// The refusal of a registered tool that the `AuthMiddleware` denies.
const REFUSED: &str = "Authorization failed for tool 't': not found or not authorized";

fn tagged() -> InjectedTool {
    answering("injected").tags(["admin"]).into()
}

#[rstest]
#[case::open_before(Layer::BeforeInjector, answering("injected").into(), (true, Ok("injected")))]
#[case::denied_before(Layer::BeforeInjector, tagged(), (false, Err(REFUSED)))]
#[case::denied_after(Layer::AfterInjector, tagged(), (false, Err(REFUSED)))]
#[case::guard_allows_and_auth_middleware_denies_before(
    Layer::BeforeInjector,
    tagged().guard(|_| Access::Allowed),
    (false, Err(REFUSED))
)]
#[case::guard_allows_and_auth_middleware_denies_after(
    Layer::AfterInjector,
    tagged().guard(|_| Access::Allowed),
    (false, Err(REFUSED))
)]
#[case::hidden_by_own_checks(
    Layer::Absent,
    answering("injected").auth(require_scopes(["admin"])).into(),
    (true, Ok("registered"))
)]
#[case::hidden_by_own_checks_under_auth_middleware(
    Layer::AfterInjector,
    answering("injected").auth(require_scopes(["admin"])).into(),
    (true, Ok("registered"))
)]
#[case::hidden_by_guard(
    Layer::AfterInjector,
    tagged().guard(|_| Access::Hidden),
    (true, Ok("registered"))
)]
#[tokio::test]
async fn an_injected_tool_passes_the_checks_of_a_registered_one(
    #[case] layer: Layer,
    #[case] injected: InjectedTool,
    #[case] expected: (bool, Result<&str, &str>),
) {
    let (listed, called) = list_and_call(&server(layer, injected)).await;

    let (listed_expected, called_expected) = expected;
    let called_expected = called_expected.map(str::to_owned).map_err(str::to_owned);
    assert_eq!((listed, called), (listed_expected, called_expected));
}
