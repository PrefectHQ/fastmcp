use axum::{
    body::{Body, to_bytes},
    http::{Request, StatusCode},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tower::ServiceExt;

use crate::{
    Context, FastMCP,
    auth::{AuthMiddleware, require_scopes, tests::TableProvider},
    tools::Tool,
    transport::HttpService,
};

#[derive(Deserialize, JsonSchema)]
struct Regional {
    #[expect(dead_code, reason = "only the schema and the headers use it")]
    #[schemars(extend("x-mcp-header" = "Region"))]
    region: String,
}

fn provider() -> TableProvider {
    TableProvider::default()
        .with("reader", "c", &["read"])
        .with("admin", "c", &["read", "admin"])
}

/// A call of `tool` by the holder of `token`, whose `Mcp-Param-Region`
/// header says `us` while its body says `eu`.
fn mismatched_call(tool: &str, token: &str) -> Request<Body> {
    versioned_call(tool, token, &Value::Null)
}

fn versioned_call(tool: &str, token: &str, version: &Value) -> Request<Body> {
    let meta = json!({
        "fastmcp":{"version":version},
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
        "io.modelcontextprotocol/clientCapabilities": {},
    });
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"_meta": meta, "name": tool, "arguments": {"region": "eu"}},
    });
    Request::post("/mcp")
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("authorization", format!("Bearer {token}"))
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/call")
        .header("mcp-name", tool)
        .header("mcp-param-region", "us")
        .body(Body::from(body.to_string()))
        .unwrap()
}

async fn send(service: HttpService, request: Request<Body>) -> (StatusCode, Value) {
    let response = service.oneshot(request).await.unwrap();
    let status = response.status();
    let body = to_bytes(Body::new(response.into_body()), usize::MAX)
        .await
        .unwrap();
    let text = String::from_utf8(body.to_vec()).unwrap();
    let data = text.lines().find_map(|line| line.strip_prefix("data: "));
    (status, serde_json::from_str(data.unwrap_or(&text)).unwrap())
}

/// The status and the error of the answer, with the tool's name taken
/// out, so that answers about two tools compare.
async fn refusal(service: HttpService, tool: &str, token: &str) -> (StatusCode, String) {
    let (status, body) = send(service, mismatched_call(tool, token)).await;
    let message = body["error"]["message"].as_str().unwrap_or_default();
    (status, message.replace(tool, "TOOL"))
}

fn regional(server: FastMCP, guarded_by_tool: bool) -> HttpService {
    let tool = Tool::new("regional", |_: Context, _: Regional| async { 0 });
    let tool = if guarded_by_tool {
        tool.auth(require_scopes(["admin"]))
    } else {
        tool
    };
    let server = server.auth(provider()).tool(tool);
    server.http_service().unwrap()
}

#[rstest]
#[case::checks_on_the_tool(FastMCP::new("s"), true)]
#[case::auth_middleware(FastMCP::new("s").middleware(AuthMiddleware::new(require_scopes(["admin"]))), false)]
#[tokio::test]
async fn a_hidden_tool_answers_a_mismatched_header_as_an_unknown_tool(
    #[case] server: FastMCP,
    #[case] guarded_by_tool: bool,
) {
    let service = regional(server, guarded_by_tool);

    let hidden = refusal(service.clone(), "regional", "reader").await;
    let unknown = refusal(service, "nothing", "reader").await;

    assert_eq!(hidden, unknown);
}

#[tokio::test]
async fn a_caller_who_may_see_the_tool_has_its_headers_checked() {
    let service = regional(FastMCP::new("s"), true);

    let (status, _) = send(service, mismatched_call("regional", "admin")).await;

    assert_eq!(status, StatusCode::BAD_REQUEST);
}

#[test]
fn outside_any_request_the_lookup_is_for_a_caller_with_no_token() {
    let tool = Tool::new("regional", |_: Context, _: Regional| async { 0 });
    let mcp = FastMCP::new("s").tool(tool.auth(require_scopes(["admin"])));

    let found = crate::auth::caller_tool(&mcp.handle(), "regional");

    assert_eq!(found, None);
}

#[rstest]
#[case::old_bound("1", "reader", StatusCode::BAD_REQUEST)]
#[case::new_unbound("2", "reader", StatusCode::OK)]
#[case::unauthorized("3", "reader", StatusCode::OK)]
#[case::admin("3", "admin", StatusCode::BAD_REQUEST)]
#[case::unknown("4", "reader", StatusCode::OK)]
#[tokio::test]
async fn header_checks_use_the_selected_version(
    #[case] version: &str,
    #[case] token: &str,
    #[case] expected: StatusCode,
) {
    let bound = Tool::new("regional", |_: Context, _: Regional| async { 0 });
    let plain = Tool::new(
        "regional",
        |_: Context, _: crate::protocol::JsonObject| async { 2 },
    );
    let server = FastMCP::new("s")
        .auth(provider())
        .tool(bound.clone().version("1"))
        .tool(plain.version("2"))
        .tool(bound.version("3").auth(require_scopes(["admin"])));
    let (status, _) = send(
        server.http_service().unwrap(),
        versioned_call("regional", token, &json!(version)),
    )
    .await;
    assert_eq!(status, expected);
}
