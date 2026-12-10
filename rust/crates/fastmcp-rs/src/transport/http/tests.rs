use axum::{
    Router,
    body::{Body, to_bytes},
    http::{Request, StatusCode},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::{net::TcpListener, sync::oneshot};
use tower::ServiceExt;

use super::{
    HttpService, LOOPBACK_HOSTS, LOOPBACK_ORIGINS, Protection, UNPROTECTED_WARNING, endpoint,
    is_loopback_host, owned, protection,
};
use crate::{
    Context, Error, FastMCP,
    client::{Client, ClientError},
    server::logs::Logs,
    tools::Tool,
    transport::HttpConfig,
};

#[derive(Deserialize, JsonSchema)]
struct Numbers {
    a: i64,
    b: i64,
}

fn server() -> FastMCP {
    FastMCP::new("http-test")
        .request_state_key("a-test-key-that-is-at-least-32-bytes")
        .tool(Tool::new("add", |_: Context, n: Numbers| async move {
            n.a + n.b
        }))
}

fn meta() -> Value {
    json!({
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
        "io.modelcontextprotocol/clientCapabilities": {},
    })
}

/// A POST of `body` to `host` with the headers every client sends, plus
/// `headers`.
fn post(host: &str, body: &Value, headers: &[(&str, &str)]) -> Request<Body> {
    let builder = Request::post("/mcp")
        .header("host", host)
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json");
    let builder = headers.iter().fold(builder, |builder, (name, value)| {
        builder.header(*name, *value)
    });
    builder.body(Body::from(body.to_string())).unwrap()
}

fn list_tools_body() -> Value {
    json!({"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {"_meta": meta()}})
}

/// A `tools/list` POST with every header a 2026-07-28 client sends.
fn list_tools(host: &str, origin: Option<&str>) -> Request<Body> {
    let headers = [
        ("mcp-protocol-version", "2026-07-28"),
        ("mcp-method", "tools/list"),
    ];
    let origin = origin.map(|origin| ("origin", origin));
    let headers: Vec<_> = headers.into_iter().chain(origin).collect();
    post(host, &list_tools_body(), &headers)
}

async fn send(service: HttpService, request: Request<Body>) -> (StatusCode, String) {
    let response = service.oneshot(request).await.unwrap();
    let status = response.status();
    let body = to_bytes(Body::new(response.into_body()), usize::MAX)
        .await
        .unwrap();
    (status, String::from_utf8(body.to_vec()).unwrap())
}

async fn status(service: HttpService, request: Request<Body>) -> StatusCode {
    send(service, request).await.0
}

#[rstest]
#[case::loopback_host_with_port("localhost:8000", None, StatusCode::OK)]
#[case::loopback_ip("127.0.0.1", None, StatusCode::OK)]
#[case::other_host("evil.example", None, StatusCode::FORBIDDEN)]
#[case::loopback_origin("localhost", Some("http://localhost:3000"), StatusCode::OK)]
#[case::other_origin("localhost", Some("https://evil.example"), StatusCode::FORBIDDEN)]
#[tokio::test]
async fn a_loopback_config_checks_host_and_origin(
    #[case] host: &str,
    #[case] origin: Option<&str>,
    #[case] expected: StatusCode,
) {
    let service = server().http_service_with(&HttpConfig::default()).unwrap();

    assert_eq!(status(service, list_tools(host, origin)).await, expected);
}

#[rstest]
#[case::listed_host("api.example.com", None, StatusCode::OK)]
#[case::unlisted_host("localhost", None, StatusCode::FORBIDDEN)]
#[case::listed_origin("api.example.com", Some("https://app.example.com"), StatusCode::OK)]
#[case::unlisted_origin(
    "api.example.com",
    Some("http://localhost:3000"),
    StatusCode::FORBIDDEN
)]
#[tokio::test]
async fn an_allowlist_replaces_the_loopback_names(
    #[case] host: &str,
    #[case] origin: Option<&str>,
    #[case] expected: StatusCode,
) {
    let config = HttpConfig::default()
        .host("0.0.0.0")
        .allowed_hosts(["api.example.com"])
        .allowed_origins(["https://app.example.com:443"]);
    let service = server().http_service_with(&config).unwrap();

    assert_eq!(status(service, list_tools(host, origin)).await, expected);
}

#[tokio::test]
async fn http_service_accepts_any_host_and_origin() {
    let service = server().http_service().unwrap();
    let request = list_tools("api.example.com", Some("https://evil.example"));

    let (status, body) = send(service, request).await;

    assert_eq!(status, StatusCode::OK, "{body}");
}

#[tokio::test]
async fn a_post_without_the_protocol_version_header_is_rejected() {
    let service = server().http_service().unwrap();
    let request = post(
        "localhost",
        &list_tools_body(),
        &[("mcp-method", "tools/list")],
    );

    let (status, body) = send(service, request).await;

    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(body.contains(r#""code":-32020"#), "{body}");
}

#[tokio::test]
async fn initialize_gets_the_unsupported_version_error() {
    let service = server().http_service().unwrap();
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "initialize",
        "params": {
            "protocolVersion": "2025-11-25",
            "capabilities": {},
            "clientInfo": {"name": "old", "version": "1"},
        },
    });

    let (_, body) = send(service, post("localhost", &body, &[])).await;

    assert!(body.contains(r#""code":-32022"#), "{body}");
    assert!(body.contains(r#""supported":["2026-07-28"]"#), "{body}");
}

#[tokio::test]
async fn the_service_mounts_in_an_axum_router() {
    let service = server().http_service().unwrap();
    let app = Router::new().nest_service("/mcp", service);

    let response = app.oneshot(list_tools("localhost", None)).await.unwrap();

    assert_eq!(response.status(), StatusCode::OK);
}

#[test]
fn debug_output_leaves_out_the_server() {
    let service = server().http_service().unwrap();

    assert_eq!(format!("{service:?}"), "HttpService { .. }");
}

#[tokio::test]
async fn http_service_fails_when_state_is_missing() {
    let tool = Tool::new("needs", |_: Context, _: Numbers| async { 0 }).requires_state::<u8>();

    let error = FastMCP::new("s").tool(tool).http_service().unwrap_err();

    assert!(matches!(error, Error::MissingState { .. }), "{error}");
}

#[tokio::test]
async fn the_endpoint_answers_404_for_another_path() {
    let service = server().http_service().unwrap();
    let request = Request::get("/other").body(Body::empty()).unwrap();

    let response = endpoint(service, "/mcp".into(), request).await;

    assert_eq!(response.status(), StatusCode::NOT_FOUND);
}

fn listed(hosts: &[&str], origins: &[&str]) -> Protection {
    Protection {
        hosts: owned(hosts),
        origins: owned(origins),
    }
}

#[rstest]
#[case::loopback(HttpConfig::default(), true, listed(&LOOPBACK_HOSTS, &LOOPBACK_ORIGINS))]
#[case::loopback_turned_off(HttpConfig::default().host_origin_protection(false), true, listed(&[], &[]))]
#[case::other_turned_on(HttpConfig::default().host_origin_protection(true), false, listed(&LOOPBACK_HOSTS, &LOOPBACK_ORIGINS))]
#[case::other_with_hosts(HttpConfig::default().allowed_hosts(["a.example"]), false, listed(&["a.example"], &LOOPBACK_ORIGINS))]
#[case::other_with_origins(HttpConfig::default().allowed_origins(["https://a.example"]), false, listed(&LOOPBACK_HOSTS, &["https://a.example"]))]
fn protection_follows_the_bind_and_the_allowlists(
    #[case] config: HttpConfig,
    #[case] loopback: bool,
    #[case] expected: Protection,
) {
    assert_eq!(protection(&config, loopback), expected);
}

#[test]
fn a_non_loopback_bind_without_an_allowlist_is_unprotected_and_warns() {
    let (logs, _guard) = Logs::capture();

    let protection = protection(&HttpConfig::default(), false);

    assert_eq!(
        (protection, logs.messages()),
        (listed(&[], &[]), vec![UNPROTECTED_WARNING.to_owned()])
    );
}

#[rstest]
#[case::localhost("localhost", true)]
#[case::localhost_uppercase("LOCALHOST", true)]
#[case::ipv4("127.0.0.1", true)]
#[case::ipv4_other_loopback("127.0.0.2", true)]
#[case::ipv6("::1", true)]
#[case::ipv6_bracketed("[::1]", true)]
#[case::any("0.0.0.0", false)]
#[case::name("example.com", false)]
fn loopback_hosts_are_recognized(#[case] host: &str, #[case] expected: bool) {
    assert_eq!(is_loopback_host(host), expected);
}

async fn listener() -> TcpListener {
    TcpListener::bind("127.0.0.1:0").await.unwrap()
}

#[tokio::test]
async fn a_client_calls_a_tool_over_a_socket() {
    let listener = listener().await;
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        server()
            .serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });

    let client = Client::connect(url.as_str()).await.unwrap();
    let result = client.call_tool("add", json!({"a": 2, "b": 3})).await;
    client.close().await.unwrap();
    stop.send(()).unwrap();

    assert_eq!(result.unwrap().data::<i64>().unwrap(), 5);
    assert!(serving.await.unwrap().is_ok());
}

#[tokio::test]
async fn serve_http_logs_the_address_it_listens_on() {
    let (logs, _guard) = Logs::capture();
    let listener = listener().await;
    let address = listener.local_addr().unwrap();
    let config = HttpConfig::default().path("/api");

    let served = server().serve_http(listener, config, async {}).await;

    assert!(served.is_ok());
    assert!(
        logs.messages()
            .contains(&format!("listening on http://{address}/api"))
    );
}

#[tokio::test]
async fn run_http_fails_when_the_port_is_taken() {
    let held = listener().await;
    let config = HttpConfig::default().port(held.local_addr().unwrap().port());

    let error = server().run_http(config).await.unwrap_err();

    assert!(matches!(error, Error::Io(_)), "{error}");
}

#[tokio::test]
async fn shutdown_ends_a_tool_call_in_flight() {
    let (started, mut waiting) = tokio::sync::mpsc::unbounded_channel();
    let wait = Tool::new("wait", move |ctx: Context, _: Numbers| {
        let started = started.clone();
        async move {
            started.send(()).unwrap();
            ctx.cancelled().await;
        }
    });
    let listener = listener().await;
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        let mcp = server().tool(wait);
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });
    let client = Client::connect(url.as_str()).await.unwrap();
    let call = tokio::spawn(async move {
        let result = client.call_tool("wait", json!({"a": 0, "b": 0})).await;
        client.close().await.unwrap();
        result
    });

    waiting.recv().await.unwrap();
    stop.send(()).unwrap();

    assert!(serving.await.unwrap().is_ok());
    assert!(matches!(
        call.await.unwrap(),
        Err(ClientError::Connect(_) | ClientError::Protocol(_))
    ));
}
