use super::rename;
use crate::{
    Context, FastMCP,
    auth::{AuthMiddleware, require_scopes, restrict_tag, tests::TableProvider},
    tools::Tool,
    transport::HttpService,
};
use axum::{
    body::{Body, to_bytes},
    http::{Request, StatusCode},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tower::ServiceExt;

#[derive(Deserialize, JsonSchema)]
struct Regional {
    #[schemars(extend("x-mcp-header" = "Region"))]
    region: String,
}

fn deploy() -> Tool {
    Tool::new("deploy", |_: Context, args: Regional| async move {
        format!("to {}", args.region)
    })
}

fn tokens() -> TableProvider {
    TableProvider::default()
        .with("reader", "c", &["read"])
        .with("admin", "c", &["read", "admin"])
}

/// A call of `tool` by the holder of `token`, with `region` in the body
/// and `header` in its `Mcp-Param-Region` header.
fn call(tool: &str, token: &str, region: &str, header: &str) -> Request<Body> {
    let meta = json!({
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
        "io.modelcontextprotocol/clientCapabilities": {},
    });
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"_meta": meta, "name": tool, "arguments": {"region": region}},
    });
    Request::post("/mcp")
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("authorization", format!("Bearer {token}"))
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/call")
        .header("mcp-name", tool)
        .header("mcp-param-region", header)
        .body(Body::from(body.to_string()))
        .unwrap()
}

/// The status of the answer, and its error or first text, with the tool's
/// name taken out so that answers about two names compare.
async fn answer(service: HttpService, tool: &str, request: Request<Body>) -> (StatusCode, String) {
    let response = service.oneshot(request).await.unwrap();
    let status = response.status();
    let body = to_bytes(Body::new(response.into_body()), usize::MAX)
        .await
        .unwrap();
    let text = String::from_utf8(body.to_vec()).unwrap();
    let data = text.lines().find_map(|line| line.strip_prefix("data: "));
    let body: Value = serde_json::from_str(data.unwrap_or(&text)).unwrap();
    let message = body["error"]["message"]
        .as_str()
        .or(body["result"]["content"][0]["text"].as_str())
        .unwrap_or_default();
    (status, message.replace(tool, "TOOL"))
}

fn regional(server: FastMCP) -> HttpService {
    server.auth(tokens()).http_service().unwrap()
}

#[rstest]
#[case::renamed_matching("ship", "admin", "eu", (StatusCode::OK, "to eu"))]
#[case::renamed_mismatched(
    "ship",
    "admin",
    "us",
    (StatusCode::BAD_REQUEST, "Mcp-Param-Region header `us` does not match body value `eu`")
)]
#[case::old_name_mismatched("deploy", "admin", "us", (StatusCode::OK, "unknown tool: TOOL"))]
#[case::hidden_mismatched("ship", "reader", "us", (StatusCode::OK, "unknown tool: TOOL"))]
#[case::absent_mismatched("nothing", "admin", "us", (StatusCode::OK, "unknown tool: TOOL"))]
#[tokio::test]
async fn headers_are_checked_against_the_tool_the_client_called(
    #[case] tool: &str,
    #[case] token: &str,
    #[case] header: &str,
    #[case] expected: (StatusCode, &str),
) {
    let server = FastMCP::new("s")
        .tool(deploy().auth(require_scopes(["admin"])))
        .add_transform(rename("deploy", "ship"));
    let service = regional(server);

    let (status, message) = answer(service, tool, call(tool, token, "eu", header)).await;

    assert_eq!((status, message.as_str()), expected);
}

#[rstest]
#[case::own_checks(FastMCP::new("s").tool(deploy().auth(require_scopes(["admin"]))))]
#[case::tag_the_transform_adds(FastMCP::new("s").tool(deploy().auth(restrict_tag("secret", ["admin"]))))]
#[tokio::test]
async fn a_hidden_tool_answers_as_an_unknown_one_under_its_new_name(#[case] server: FastMCP) {
    let server = server.add_transform(rename("deploy", "ship").tagged(&["secret"]));
    let service = regional(server);

    let hidden = answer(service.clone(), "ship", call("ship", "reader", "eu", "us")).await;
    let allowed = answer(service.clone(), "ship", call("ship", "admin", "eu", "eu")).await;
    let absent = answer(service, "nothing", call("nothing", "reader", "eu", "us")).await;

    assert_eq!((hidden, allowed.1), (absent, "to eu".to_owned()));
}

#[tokio::test]
async fn an_auth_middleware_judges_the_tool_under_its_new_name() {
    let server = FastMCP::new("s")
        .tool(deploy())
        .middleware(AuthMiddleware::new(restrict_tag("secret", ["admin"])))
        .add_transform(rename("deploy", "ship").tagged(&["secret"]));
    let service = regional(server);

    let refused = answer(service.clone(), "ship", call("ship", "reader", "eu", "eu")).await;
    let allowed = answer(service, "ship", call("ship", "admin", "eu", "eu")).await;

    assert_eq!(
        (refused.1, allowed.1),
        (
            "Authorization failed for tool 'TOOL': insufficient scope (required: admin)".to_owned(),
            "to eu".to_owned()
        )
    );
}

#[tokio::test]
async fn a_mounted_middleware_denial_does_not_leak_header_requirements() {
    let child = FastMCP::new("child")
        .tool(deploy())
        .middleware(AuthMiddleware::new(restrict_tag("secret", ["admin"])))
        .add_transform(rename("deploy", "ship").tagged(&["secret"]));
    let service = regional(FastMCP::new("gateway").mount(&child, Some("ops")));

    let hidden = answer(
        service.clone(),
        "ops_ship",
        call("ops_ship", "reader", "eu", "us"),
    )
    .await;
    let absent = answer(
        service.clone(),
        "nothing",
        call("nothing", "reader", "eu", "us"),
    )
    .await;
    let matching = answer(
        service.clone(),
        "ops_ship",
        call("ops_ship", "reader", "eu", "eu"),
    )
    .await;
    let allowed = answer(service, "ops_ship", call("ops_ship", "admin", "eu", "us")).await;

    assert_eq!(hidden, matching);
    assert_eq!(hidden.0, absent.0);
    assert_eq!(allowed.0, StatusCode::BAD_REQUEST);
}

#[rstest]
#[case::renamed("deploy", "west_ops_send")]
#[case::unchanged("other", "west_ops_deploy")]
#[tokio::test]
async fn a_parent_transform_cannot_expose_a_mounted_tools_header_requirements(
    #[case] renamed: &str,
    #[case] mounted: &'static str,
) {
    let child = FastMCP::new("child").tool(deploy().auth(restrict_tag("secret", ["admin"])));
    let regional_server =
        FastMCP::new("regional").mount_with_tool_names(&child, Some("ops"), [(renamed, "send")]);
    let gateway = FastMCP::new("gateway")
        .mount(&regional_server, Some("west"))
        .add_transform(rename(mounted, "ship").tagged(&["secret"]));
    let client = crate::client::Client::connect(&gateway).await.unwrap();
    let listed = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    assert_eq!(listed.len(), 0);
    let service = regional(gateway);

    let hidden = answer(service.clone(), "ship", call("ship", "reader", "eu", "us")).await;
    let absent = answer(
        service.clone(),
        "nothing",
        call("nothing", "reader", "eu", "us"),
    )
    .await;
    let allowed = answer(service, "ship", call("ship", "admin", "eu", "eu")).await;

    assert_eq!(hidden, absent);
    assert_eq!(allowed.1, "to eu");
}

#[tokio::test]
async fn removing_a_restricted_tag_keeps_the_original_header_policy() {
    let server = FastMCP::new("s")
        .tool(deploy().tags(["secret"]))
        .middleware(AuthMiddleware::new(restrict_tag("secret", ["admin"])))
        .add_transform(rename("deploy", "ship").tagged(&["public"]));
    let service = regional(server);

    let hidden = answer(service.clone(), "ship", call("ship", "reader", "eu", "us")).await;
    let absent = answer(
        service.clone(),
        "nothing",
        call("nothing", "reader", "eu", "us"),
    )
    .await;
    let allowed = answer(service, "ship", call("ship", "admin", "eu", "eu")).await;

    assert_eq!(hidden, absent);
    assert_eq!(allowed.1, "to eu");
}

#[rstest]
#[case::renamed("ship")]
#[case::original("deploy")]
#[tokio::test]
async fn a_disabled_tool_has_the_header_behavior_of_an_unknown_tool(#[case] disabled: &str) {
    let server = FastMCP::new("s")
        .tool(deploy())
        .add_transform(rename("deploy", "ship"))
        .disable(crate::visibility::Match::default().names([disabled]));
    let service = regional(server.clone());
    let hidden = answer(service.clone(), "ship", call("ship", "admin", "eu", "us")).await;
    let missing = answer(service.clone(), "other", call("other", "admin", "eu", "us")).await;
    server
        .handle()
        .enable(crate::visibility::Match::default().names([disabled]));
    let visible = answer(service, "ship", call("ship", "admin", "eu", "us")).await;
    assert_eq!(hidden, missing);
    assert_eq!(visible.0, StatusCode::BAD_REQUEST);
}

async fn rewritten_call(tool: &str, rewrite: fn(String) -> String) -> Request<Body> {
    let (parts, body) = call(tool, "admin", "eu", "us").into_parts();
    let bytes = to_bytes(body, usize::MAX).await.unwrap();
    let text = rewrite(String::from_utf8(bytes.to_vec()).unwrap());
    Request::from_parts(parts, Body::from(text))
}

#[rstest]
#[case::escaped(|text: String| text.replace("tools/call", r"tools\u002fcall"))]
#[case::extra(|text| format!("{text} {{}}"))]
#[tokio::test]
async fn disabled_header_checks_match_unknown_calls_for_each_json_spelling(
    #[case] rewrite: fn(String) -> String,
) {
    let service = regional(
        FastMCP::new("s")
            .tool(deploy())
            .disable(crate::visibility::Match::default().names(["deploy"])),
    );
    let hidden = answer(
        service.clone(),
        "deploy",
        rewritten_call("deploy", rewrite).await,
    )
    .await;
    let absent = answer(service, "absent", rewritten_call("absent", rewrite).await).await;
    assert_eq!(hidden, absent);
}

#[derive(Deserialize, JsonSchema)]
struct CaseVariant {
    #[schemars(extend("X-MCP-Header" = "Region"))]
    region: String,
}

#[tokio::test]
async fn a_case_variant_annotation_cannot_reveal_a_disabled_tool() {
    let tool = Tool::new("deploy", |_: Context, args: CaseVariant| async move {
        args.region
    });
    let service = regional(
        FastMCP::new("s")
            .tool(tool)
            .disable(crate::visibility::Match::default().names(["deploy"])),
    );
    let hidden = answer(
        service.clone(),
        "deploy",
        call("deploy", "admin", "eu", "us"),
    )
    .await;
    let absent = answer(service, "absent", call("absent", "admin", "eu", "us")).await;
    assert_eq!(hidden, absent);
}

#[tokio::test]
async fn session_rules_hide_header_annotations_from_their_caller() {
    use crate::{AccessToken, CancellationToken, visibility::Match};
    let s = FastMCP::new("s").tool(deploy());
    let snapshot=serde_json::from_value(json!({"requestId":1,"method":"tools/call","meta":{},"accessToken":AccessToken::new("token","c",[])})).unwrap();
    let ctx = Context::detached(&s.handle(), snapshot, (), CancellationToken::new()).unwrap();
    ctx.disable_components(Match::all()).await.unwrap();
    let observed = answer(regional(s), "deploy", call("deploy", "admin", "eu", "us")).await;
    assert_eq!(observed, (StatusCode::OK, "unknown tool: TOOL".into()));
}

#[tokio::test]
async fn unreadable_session_rules_refuse_the_header_check() {
    use crate::{
        AccessToken, CancellationToken,
        protocol::JsonObject,
        store::{AnyStore, MemoryStore, Store, Ttl},
    };
    let store = AnyStore::new(MemoryStore::new());
    let s = FastMCP::new("s")
        .tool(deploy())
        .session_store(store.clone());
    let snapshot=serde_json::from_value(json!({"requestId":1,"method":"tools/call","meta":{},"accessToken":AccessToken::new("token","c",[])})).unwrap();
    let ctx = Context::detached(&s.handle(), snapshot, (), CancellationToken::new()).unwrap();
    store
        .put(
            "fastmcp_state",
            &ctx.rules_key().unwrap(),
            JsonObject::new(),
            Ttl::Never,
        )
        .await
        .unwrap();
    let result = regional(s)
        .oneshot(call("deploy", "admin", "eu", "us"))
        .await
        .unwrap();
    assert_eq!(result.status(), StatusCode::INTERNAL_SERVER_ERROR);
}
