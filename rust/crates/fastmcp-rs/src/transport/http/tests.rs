use axum::{
    Router,
    body::{Body, to_bytes},
    http::{Request, StatusCode},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
#[cfg(feature = "http-client")]
use std::sync::{
    Arc,
    atomic::{AtomicBool, Ordering},
};

use tokio::{net::TcpListener, sync::oneshot};
#[cfg(feature = "http-client")]
use tokio::{sync::Notify, task::JoinHandle};
use tower::ServiceExt;

use super::{
    HttpService, LocalAddress, Routes, UNLISTED_WARNING, endpoint, guard,
    guard::{Guard, Mode},
};
#[cfg(feature = "http-client")]
use crate::client::ClientError;
use crate::{
    Context, Error, FastMCP,
    client::Client,
    server::{lifespan::NOT_STARTED_WARNING, logs::Logs},
    tools::Tool,
    transport::{HttpConfig, settings::Protection},
};

mod auth;
mod card;
mod limits;
mod notify;
mod routes;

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
#[case::other_host("evil.example", None, StatusCode::MISDIRECTED_REQUEST)]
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
#[case::loopback_host("localhost", None, StatusCode::OK)]
#[case::unlisted_host("evil.example", None, StatusCode::MISDIRECTED_REQUEST)]
#[case::listed_origin("api.example.com", Some("https://app.example.com"), StatusCode::OK)]
#[case::same_origin("api.example.com", Some("http://api.example.com"), StatusCode::OK)]
#[case::unlisted_origin(
    "api.example.com",
    Some("http://localhost:3000"),
    StatusCode::FORBIDDEN
)]
#[tokio::test]
async fn an_allowlist_adds_to_the_loopback_names(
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

#[derive(Deserialize, JsonSchema)]
struct Regional {
    #[expect(dead_code, reason = "only the schema and the headers use it")]
    #[schemars(extend("x-mcp-header" = "Region"))]
    region: String,
}

#[derive(Deserialize, JsonSchema)]
struct Ratio {
    #[expect(dead_code, reason = "only the schema uses it")]
    #[schemars(extend("x-mcp-header" = "Ratio"))]
    ratio: f64,
}

#[tokio::test]
async fn a_server_with_a_number_in_a_header_does_not_start() {
    let tool = Tool::new("ratio", |_: Context, _: Ratio| async { 0 });

    let error = FastMCP::new("s").tool(tool).http_service().unwrap_err();

    assert!(
        matches!(&error, Error::InvalidTool { tool, reason } if tool == "ratio" && reason.contains("string, integer, or boolean")),
        "{error}"
    );
}

fn call_regional(headers: &[(&str, &str)]) -> Request<Body> {
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"_meta": meta(), "name": "regional", "arguments": {"region": "eu"}},
    });
    let base = [
        ("mcp-protocol-version", "2026-07-28"),
        ("mcp-method", "tools/call"),
        ("mcp-name", "regional"),
    ];
    let headers: Vec<_> = base.iter().chain(headers).copied().collect();
    post("localhost", &body, &headers)
}

fn regional() -> Tool {
    Tool::new("regional", |_: Context, _: Regional| async { 0 })
}

/// A server with the tool `regional` of its own.
fn own_regional() -> FastMCP {
    FastMCP::new("s").tool(regional())
}

/// A server that serves `regional` from a mounted server, through a
/// provider.
fn mounted_regional() -> FastMCP {
    FastMCP::new("s").mount(&FastMCP::new("child").tool(regional()), None)
}

#[rstest]
#[case::missing(&[], StatusCode::BAD_REQUEST)]
#[case::mismatched(&[("mcp-param-region", "us")], StatusCode::BAD_REQUEST)]
#[case::matching(&[("mcp-param-region", "eu")], StatusCode::OK)]
#[tokio::test]
async fn a_tool_that_annotates_a_header_has_it_checked(
    #[case] headers: &[(&str, &str)],
    #[case] expected: StatusCode,
    #[values(own_regional, mounted_regional)] server: fn() -> FastMCP,
) {
    let service = server().http_service().unwrap();

    let (status, body) = send(service, call_regional(headers)).await;

    assert_eq!(status, expected, "{body}");
}

/// `server` behind an `AuthMiddleware` that a caller with no token fails.
fn guarded(server: fn() -> FastMCP) -> FastMCP {
    let checks = crate::auth::AuthMiddleware::new(crate::auth::require_scopes(["admin"]));
    server().middleware(checks)
}

#[rstest]
#[tokio::test]
async fn a_tool_the_auth_middleware_hides_answers_a_mismatched_header_as_an_absent_one(
    #[values(own_regional, mounted_regional)] server: fn() -> FastMCP,
) {
    let service = guarded(server).http_service().unwrap();

    let (status, body) = send(service, call_regional(&[("mcp-param-region", "us")])).await;

    assert_eq!(
        (status, body.contains("not found or not authorized")),
        (StatusCode::OK, true),
        "{body}"
    );
}

#[tokio::test]
async fn a_call_of_a_tool_no_provider_has_is_unknown() {
    let service = mounted_regional().http_service().unwrap();
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"_meta": meta(), "name": "other", "arguments": {}},
    });
    let headers = [
        ("mcp-protocol-version", "2026-07-28"),
        ("mcp-method", "tools/call"),
        ("mcp-name", "other"),
    ];

    let (status, body) = send(service, post("localhost", &body, &headers)).await;

    assert_eq!(
        (status, body.contains("unknown tool: other")),
        (StatusCode::OK, true),
        "{body}"
    );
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

    let server = server();
    let routes = Routes::new(&server, &HttpConfig::default(), None).unwrap();

    let response = endpoint(service, "/mcp".into(), routes, request).await;

    assert_eq!(response.status(), StatusCode::NOT_FOUND);
}

#[rstest]
#[case::empty_hosts(
    HttpConfig::default().allowed_hosts(Vec::<String>::new()),
    "evil.example",
    None,
    StatusCode::MISDIRECTED_REQUEST
)]
#[case::empty_hosts_any_bind(
    HttpConfig::default().host("0.0.0.0").allowed_hosts(Vec::<String>::new()),
    "evil.example",
    None,
    StatusCode::MISDIRECTED_REQUEST
)]
#[case::empty_origins(
    HttpConfig::default().host_origin_protection(true).allowed_origins(Vec::<String>::new()),
    "localhost",
    Some("https://evil.example"),
    StatusCode::FORBIDDEN
)]
#[tokio::test]
async fn an_empty_allowlist_allows_nothing_beyond_the_loopback_names(
    #[case] config: HttpConfig,
    #[case] host: &str,
    #[case] origin: Option<&str>,
    #[case] expected: StatusCode,
) {
    let service = server().http_service_with(&config).unwrap();

    assert_eq!(status(service, list_tools(host, origin)).await, expected);
}

fn checks(mode: Mode, bind: &str) -> Guard {
    Guard {
        mode,
        hosts: None,
        origins: None,
        bind: bind.to_owned(),
    }
}

#[rstest]
#[case::loopback(
    HttpConfig::default(),
    "127.0.0.1",
    Some(checks(Mode::Auto, "127.0.0.1"))
)]
#[case::loopback_turned_off(HttpConfig::default().host_origin_protection(false), "127.0.0.1", None)]
#[case::other_turned_on(HttpConfig::default().host_origin_protection(true), "0.0.0.0", Some(checks(Mode::Strict, "0.0.0.0")))]
#[case::other_auto(HttpConfig { host_origin_protection: Some(Protection::Auto), ..HttpConfig::default() }, "0.0.0.0", Some(checks(Mode::Auto, "0.0.0.0")))]
#[case::other_with_hosts(
    HttpConfig::default().allowed_hosts(["a.example"]),
    "0.0.0.0",
    Some(Guard { hosts: Some(vec!["a.example".to_owned()]), ..checks(Mode::Auto, "0.0.0.0") }),
)]
#[case::other_with_origins(
    HttpConfig::default().allowed_origins(["https://a.example"]),
    "0.0.0.0",
    Some(Guard { origins: Some(vec!["https://a.example".to_owned()]), ..checks(Mode::Auto, "0.0.0.0") }),
)]
fn the_checks_follow_the_bind_and_the_allowlists(
    #[case] config: HttpConfig,
    #[case] bind: &str,
    #[case] expected: Option<Guard>,
) {
    assert_eq!(guard(&config, bind), expected);
}

#[test]
fn a_non_loopback_bind_without_an_allowlist_checks_only_the_origin_and_warns() {
    let (logs, _guard) = Logs::capture();

    let guard = guard(&HttpConfig::default(), "0.0.0.0");

    assert_eq!(
        (guard, logs.messages()),
        (
            Some(checks(Mode::OriginOnly, "0.0.0.0")),
            vec![UNLISTED_WARNING.to_owned()]
        )
    );
}

#[rstest]
#[case::same_origin("api.example.com", Some("https://api.example.com"), StatusCode::OK)]
#[case::same_origin_with_port(
    "api.example.com:8000",
    Some("http://api.example.com:8000"),
    StatusCode::OK
)]
#[case::other_origin("api.example.com", Some("https://evil.example"), StatusCode::FORBIDDEN)]
#[case::other_port(
    "api.example.com:8000",
    Some("http://api.example.com:9000"),
    StatusCode::FORBIDDEN
)]
#[case::default_port_spelled_out(
    "api.example.com:443",
    Some("https://api.example.com"),
    StatusCode::OK
)]
#[case::host_in_other_case("API.example.com", Some("https://api.EXAMPLE.com"), StatusCode::OK)]
#[case::proxy_rewrote_host("backend:8000", Some("https://api.example.com"), StatusCode::FORBIDDEN)]
#[case::no_origin("api.example.com", None, StatusCode::OK)]
#[tokio::test]
async fn an_unlisted_non_loopback_server_requires_the_origin_to_match_the_host(
    #[case] host: &str,
    #[case] origin: Option<&str>,
    #[case] expected: StatusCode,
) {
    let service = server()
        .http_service_with(&HttpConfig::default().host("0.0.0.0"))
        .unwrap();

    assert_eq!(status(service, list_tools(host, origin)).await, expected);
}

#[tokio::test]
async fn turning_protection_off_allows_a_foreign_origin() {
    let config = HttpConfig::default()
        .host("0.0.0.0")
        .host_origin_protection(false);
    let service = server().http_service_with(&config).unwrap();
    let request = list_tools("api.example.com", Some("https://evil.example"));

    assert_eq!(status(service, request).await, StatusCode::OK);
}

/// The status line of the response to a `tools/list` POST sent to `address`
/// over a new connection, with `host` as its `Host` header.
async fn raw_status(address: std::net::SocketAddr, host: &str) -> String {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let body = list_tools_body().to_string();
    let request = format!(
        "POST /mcp HTTP/1.1\r\nHost: {host}\r\nAccept: application/json, text/event-stream\r\nContent-Type: application/json\r\nMcp-Protocol-Version: 2026-07-28\r\nMcp-Method: tools/list\r\nConnection: close\r\nContent-Length: {}\r\n\r\n{body}",
        body.len()
    );
    let mut stream = tokio::net::TcpStream::connect(address).await.unwrap();
    stream.write_all(request.as_bytes()).await.unwrap();
    let mut response = String::new();
    stream.read_to_string(&mut response).await.unwrap();
    response.lines().next().unwrap().to_owned()
}

/// Serves `server()` on every interface with `config`, sends one request
/// over loopback with `host` as its `Host`, and returns the status line.
async fn loopback_status(config: HttpConfig, host: &str) -> String {
    let listener = TcpListener::bind("0.0.0.0:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        server().serve_http(listener, config, shutdown).await
    });

    let line = raw_status(([127, 0, 0, 1], port).into(), host).await;
    stop.send(()).unwrap();

    assert!(serving.await.unwrap().is_ok());
    line
}

fn auto() -> HttpConfig {
    HttpConfig {
        host_origin_protection: Some(Protection::Auto),
        ..HttpConfig::default().host("0.0.0.0")
    }
}

#[rstest]
#[case::auto_other_host(auto(), "evil.example", "HTTP/1.1 421 Misdirected Request")]
#[case::auto_loopback_host(auto(), "localhost", "HTTP/1.1 200 OK")]
#[case::listed_other_host(
    HttpConfig::default().host("0.0.0.0").allowed_hosts(["api.example.com"]),
    "evil.example",
    "HTTP/1.1 421 Misdirected Request"
)]
// Python installs no guard for a non-loopback bind with no settings, so a
// proxy on the same machine that forwards the public Host is served.
#[case::unset_public_host(
    HttpConfig::default().host("0.0.0.0"),
    "api.example.com",
    "HTTP/1.1 200 OK"
)]
#[tokio::test]
async fn a_loopback_connection_to_a_wildcard_bind_is_checked_when_asked(
    #[case] config: HttpConfig,
    #[case] host: &str,
    #[case] expected: &str,
) {
    assert_eq!(loopback_status(config, host).await, expected);
}

/// A request with no `Host` header, as HTTP/2 sends, whose URI has the
/// authority.
fn without_host_header(authority: &str, origin: Option<&str>) -> Request<Body> {
    let mut builder = Request::post(format!("http://{authority}/mcp"))
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/list");
    if let Some(origin) = origin {
        builder = builder.header("origin", origin);
    }
    builder
        .body(Body::from(list_tools_body().to_string()))
        .unwrap()
}

#[rstest]
#[case::own_origin(
    HttpConfig::default().host("0.0.0.0"),
    "api.example.com",
    Some("https://api.example.com"),
    StatusCode::OK
)]
#[case::other_origin(
    HttpConfig::default().host("0.0.0.0"),
    "api.example.com",
    Some("https://evil.example"),
    StatusCode::FORBIDDEN
)]
#[case::loopback_bind_other_host(
    HttpConfig::default(),
    "evil.example",
    None,
    StatusCode::MISDIRECTED_REQUEST
)]
#[case::loopback_bind_loopback_host(HttpConfig::default(), "localhost:8000", None, StatusCode::OK)]
#[tokio::test]
async fn the_uri_authority_stands_in_for_a_missing_host_header(
    #[case] config: HttpConfig,
    #[case] authority: &str,
    #[case] origin: Option<&str>,
    #[case] expected: StatusCode,
) {
    let service = server().http_service_with(&config).unwrap();

    let request = without_host_header(authority, origin);

    assert_eq!(status(service, request).await, expected);
}

#[tokio::test]
async fn a_mounted_service_checks_loopback_connections_when_served_with_the_local_address() {
    let listener = TcpListener::bind("0.0.0.0:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let service = server().http_service_with(&auto()).unwrap();
    let app = Router::new()
        .nest_service("/mcp", service)
        .into_make_service_with_connect_info::<LocalAddress>();
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        axum::serve(listener, app)
            .with_graceful_shutdown(shutdown)
            .await
    });

    let line = raw_status(([127, 0, 0, 1], port).into(), "evil.example").await;
    stop.send(()).unwrap();

    assert_eq!(line, "HTTP/1.1 421 Misdirected Request");
    assert!(serving.await.unwrap().is_ok());
}

async fn listener() -> TcpListener {
    TcpListener::bind("127.0.0.1:0").await.unwrap()
}

#[cfg(feature = "http-client")]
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

/// Raises the signal at this test process.  `stop_signal` has installed its
/// handlers by then, so the process is not terminated.
#[cfg(unix)]
#[rstest]
#[case::interrupt("INT")]
#[case::terminate("TERM")]
#[tokio::test]
async fn stop_signal_resolves_when_the_process_is_signaled(#[case] signal: &str) {
    let stopped = super::stop_signal().unwrap();

    let sent = std::process::Command::new("kill")
        .args(["-s", signal, &std::process::id().to_string()])
        .status()
        .unwrap();

    assert!(sent.success());
    tokio::time::timeout(std::time::Duration::from_secs(10), stopped)
        .await
        .unwrap();
}

#[tokio::test]
async fn run_http_fails_when_the_port_is_taken() {
    let held = listener().await;
    let config = HttpConfig::default().port(held.local_addr().unwrap().port());

    let error = server().run_http(config).await.unwrap_err();

    assert!(matches!(error, Error::Io(_)), "{error}");
}

/// Serves `mcp` on a socket until `stop` fires, from a task that returns
/// what `serve_http` returned.
#[cfg(feature = "http-client")]
async fn serving(mcp: FastMCP) -> (String, oneshot::Sender<()>, JoinHandle<Result<(), Error>>) {
    let listener = listener().await;
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });
    (url, stop, serving)
}

/// Calls `tool` over HTTP from a task that returns the result's text.
#[cfg(feature = "http-client")]
async fn calling(url: &str, tool: &'static str) -> JoinHandle<Result<String, ClientError>> {
    let client = Client::connect(url).await.unwrap();
    tokio::spawn(async move {
        let result = client.call_tool(tool, json!({"a": 0, "b": 0})).await;
        client.close().await.unwrap();
        Ok(result?.text().unwrap().to_owned())
    })
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn a_call_in_flight_at_shutdown_sees_cancellation_and_gets_its_result() {
    let (started, mut waiting) = tokio::sync::mpsc::unbounded_channel();
    let wait = Tool::new("wait", move |ctx: Context, _: Numbers| {
        let started = started.clone();
        async move {
            started.send(()).unwrap();
            ctx.cancelled().await;
            format!("stopped, cancelled: {}", ctx.is_cancelled())
        }
    });
    let (url, stop, serving) = serving(server().tool(wait)).await;
    let call = calling(&url, "wait").await;

    waiting.recv().await.unwrap();
    stop.send(()).unwrap();

    assert_eq!(call.await.unwrap().unwrap(), "stopped, cancelled: true");
    assert!(serving.await.unwrap().is_ok());
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn serve_http_waits_for_a_handler_that_ignores_cancellation() {
    let (started, mut waiting) = tokio::sync::mpsc::unbounded_channel();
    let release = Arc::new(Notify::new());
    let finished = Arc::new(AtomicBool::new(false));
    let (tool_release, tool_finished) = (Arc::clone(&release), Arc::clone(&finished));
    let stubborn = Tool::new("stubborn", move |ctx: Context, _: Numbers| {
        let (started, release, finished) = (
            started.clone(),
            Arc::clone(&tool_release),
            Arc::clone(&tool_finished),
        );
        async move {
            started.send(()).unwrap();
            ctx.cancelled().await;
            release.notified().await;
            finished.store(true, Ordering::SeqCst);
            "finished"
        }
    });
    let (url, stop, serving) = serving(server().tool(stubborn)).await;
    let call = calling(&url, "stubborn").await;

    waiting.recv().await.unwrap();
    stop.send(()).unwrap();
    release.notify_one();

    assert_eq!(call.await.unwrap().unwrap(), "finished");
    assert!(serving.await.unwrap().is_ok());
    assert!(finished.load(Ordering::SeqCst));
}

fn tagged() -> FastMCP {
    server().tool(Tool::new("tag", |ctx: Context, _: Numbers| async move {
        let headers = ctx.http_headers();
        let tag = headers.and_then(|headers| headers.get("x-tag")?.to_str().ok());
        tag.unwrap_or("none").to_owned()
    }))
}

#[tokio::test]
async fn a_handler_reads_the_http_headers() {
    let service = tagged().http_service().unwrap();
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"name": "tag", "arguments": {"a": 0, "b": 0}, "_meta": meta()},
    });
    let headers = [
        ("mcp-protocol-version", "2026-07-28"),
        ("mcp-method", "tools/call"),
        ("mcp-name", "tag"),
        ("x-tag", "blue"),
    ];

    let (_, body) = send(service, post("localhost", &body, &headers)).await;

    assert!(body.contains(r#""text":"blue""#), "{body}");
}

#[tokio::test]
async fn a_handler_has_no_http_headers_in_memory() {
    let client = Client::connect(&tagged()).await.unwrap();

    let result = client.call_tool("tag", json!({"a": 0, "b": 0})).await;
    client.close().await.unwrap();

    assert_eq!(result.unwrap().text(), Some("none"));
}

/// A tool that says whether the request had the header `name`, as seen by
/// `http_headers` or, when `all` is true, by `all_http_headers`.
fn sees_header(all: bool) -> FastMCP {
    server().tool(Tool::new("has", move |ctx: Context, n: Named| async move {
        let headers = if all {
            ctx.all_http_headers()
        } else {
            ctx.http_headers()
        };
        headers.is_some_and(|headers| headers.contains_key(n.name.as_str()))
    }))
}

#[derive(Deserialize, JsonSchema)]
struct Named {
    name: String,
}

async fn header_seen(all: bool, name: &str) -> bool {
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"name": "has", "arguments": {"name": name}, "_meta": meta()},
    });
    let headers = [
        ("mcp-protocol-version", "2026-07-28"),
        ("mcp-method", "tools/call"),
        ("mcp-name", "has"),
        ("authorization", "Bearer secret"),
        ("cookie", "session=secret"),
        ("proxy-authorization", "Basic secret"),
        ("connection", "keep-alive"),
        ("x-tenant", "acme"),
    ];
    let service = sees_header(all).http_service().unwrap();

    let (_, body) = send(service, post("localhost", &body, &headers)).await;

    body.contains(r#""text":"true""#)
}

#[rstest]
#[case::authorization("authorization", false)]
#[case::cookie("cookie", false)]
#[case::proxy_authorization("proxy-authorization", false)]
#[case::connection("connection", false)]
#[case::host("host", false)]
#[case::content_type("content-type", false)]
#[case::other_headers("x-tenant", true)]
#[tokio::test]
async fn http_headers_leaves_out_credentials_and_hop_by_hop_headers(
    #[case] name: &str,
    #[case] present: bool,
) {
    assert_eq!(header_seen(false, name).await, present);
}

#[rstest]
#[case::authorization("authorization")]
#[case::cookie("cookie")]
#[case::proxy_authorization("proxy-authorization")]
#[case::connection("connection")]
#[case::other_headers("x-tenant")]
#[tokio::test]
async fn all_http_headers_keeps_every_header(#[case] name: &str) {
    assert!(header_seen(true, name).await);
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn serve_http_runs_the_lifespan_around_serving() {
    let (mcp, mut received) = crate::server::lifespan::tests::recorded();
    let (url, stop, serving) = serving(mcp).await;

    let client = Client::connect(url.as_str()).await.unwrap();
    client.close().await.unwrap();
    stop.send(()).unwrap();
    let served = serving.await.unwrap();

    assert!(served.is_ok());
    assert_eq!(
        crate::server::lifespan::tests::drain(&mut received),
        [
            "start test.example/recorder on s",
            "stop test.example/recorder"
        ]
    );
}

#[tokio::test]
async fn serve_http_does_not_serve_when_an_extension_fails_to_start() {
    let (events, _received) = tokio::sync::mpsc::unbounded_channel();
    let failing = crate::server::lifespan::tests::Recorder {
        name: "test.example/failing",
        fails: true,
        events,
    };

    let served = FastMCP::new("s")
        .extension(failing)
        .serve_http(listener().await, HttpConfig::default(), async {})
        .await;

    assert!(matches!(served, Err(Error::ExtensionStart { .. })));
}

#[tokio::test]
async fn an_embedded_service_shares_the_registry_and_the_lifespan() {
    let (mcp, mut received) = crate::server::lifespan::tests::recorded();
    let first = mcp.http_service().unwrap();
    let second = mcp.clone().http_service().unwrap();
    let running = mcp.start().await.unwrap();
    mcp.handle()
        .add_tool(Tool::new("late", |_: Context, _: Numbers| async { 0 }))
        .unwrap();

    let (_, one) = send(first, list_tools("localhost", None)).await;
    let (_, two) = send(second, list_tools("localhost", None)).await;
    running.stop().await;

    assert!(
        one.contains("\"late\"") && two.contains("\"late\""),
        "{one} {two}"
    );
    assert_eq!(
        crate::server::lifespan::tests::drain(&mut received),
        [
            "start test.example/recorder on s",
            "stop test.example/recorder"
        ]
    );
}

/// An application's extension, which has nothing to start.
struct Quiet;

impl crate::extension::ServerExtension for Quiet {
    fn identifier(&self) -> &'static str {
        "x.test/quiet"
    }
}

fn reviewer() -> FastMCP {
    let skill = crate::skills::Skill::new("review", "Review a change.", "Read the diff.\n");
    FastMCP::new("s").skill(skill.unwrap())
}

#[rstest]
#[case::an_extension_never_started(reviewer().extension(Quiet), false, 1)]
#[case::an_extension_started(reviewer().extension(Quiet), true, 0)]
#[case::only_the_server_own_extension(reviewer(), false, 0)]
#[tokio::test]
async fn an_embedded_service_warns_once_when_its_extensions_never_started(
    #[case] mcp: FastMCP,
    #[case] started: bool,
    #[case] warnings: usize,
) {
    let service = mcp.http_service().unwrap();
    let running = futures::future::OptionFuture::from(started.then(|| mcp.start())).await;
    let (logs, guard) = Logs::capture();

    send(service.clone(), list_tools("localhost", None)).await;
    send(service, list_tools("localhost", None)).await;
    drop(guard);
    futures::future::OptionFuture::from(running.map(|r| r.unwrap().stop())).await;

    let messages = logs.messages();
    let warned = messages.iter().filter(|m| *m == NOT_STARTED_WARNING);
    assert_eq!(warned.count(), warnings, "{messages:?}");
}

#[cfg(feature = "http-client")]
#[tokio::test]
async fn shutting_down_an_embedded_service_ends_its_listen_streams() {
    let service = server().http_service().unwrap();
    let app = Router::new().route_service("/mcp", service.clone());
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let (stop, stopped) = oneshot::channel::<()>();
    let served = tokio::spawn(async move {
        axum::serve(
            listener,
            app.into_make_service_with_connect_info::<LocalAddress>(),
        )
        .with_graceful_shutdown(async move {
            drop(stopped.await);
            service.shutdown();
        })
        .await
    });
    let client = Client::builder()
        .on_tool_list_changed(|| {})
        .connect(format!("http://{address}/mcp"))
        .await
        .unwrap();

    stop.send(()).unwrap();

    served.await.unwrap().unwrap();
    drop(client);
}

#[rstest]
#[case::missing(&[], StatusCode::BAD_REQUEST)]
#[case::mismatched(&[("mcp-param-region", "us")], StatusCode::BAD_REQUEST)]
#[case::matching(&[("mcp-param-region", "eu")], StatusCode::OK)]
#[tokio::test]
async fn headers_follow_the_injected_tool(
    #[case] headers: &[(&str, &str)],
    #[case] expected: StatusCode,
) {
    let service = FastMCP::new("s")
        .middleware(crate::middleware::ToolInjectionMiddleware::new(
            [regional()],
        ))
        .http_service()
        .unwrap();
    let (status, body) = send(service, call_regional(headers)).await;
    assert_eq!(status, expected, "{body}");
}

#[tokio::test]
async fn an_injected_tool_replaces_the_registered_header_binding() {
    let unbound = Tool::new(
        "regional",
        |_: Context, _: crate::protocol::JsonObject| async { 1 },
    );
    let service = own_regional()
        .middleware(crate::middleware::ToolInjectionMiddleware::new([unbound]))
        .http_service()
        .unwrap();
    let (status, body) = send(service, call_regional(&[("mcp-param-region", "us")])).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}
