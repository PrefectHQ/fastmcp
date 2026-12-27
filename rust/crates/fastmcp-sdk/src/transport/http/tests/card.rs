//! The Server Card at `<endpoint>/server-card`.

use axum::{
    Router,
    body::{Body, to_bytes},
    http::{Method, Request, StatusCode, header::HeaderMap},
};
use rstest::rstest;
use serde_json::{Value, json};
use tower::ServiceExt;

use super::{meta, server};
use crate::{
    Error, FastMCP,
    auth::tests::TableProvider,
    transport::{
        HttpConfig,
        card::{MEDIA_TYPE, SCHEMA_URL, ServerCardConfig},
        http::{Routes, endpoint},
    },
};

fn carded() -> FastMCP {
    server()
        .version("1.2.3")
        .server_card(ServerCardConfig::new("com.example/weather", "Forecasts."))
}

fn get(path: &str, headers: &[(&str, &str)]) -> Request<Body> {
    request(Method::GET, path, headers)
}

fn request(method: Method, path: &str, headers: &[(&str, &str)]) -> Request<Body> {
    let builder = Request::builder()
        .method(method)
        .uri(path)
        .header("host", "localhost:8000");
    let builder = headers.iter().fold(builder, |builder, (name, value)| {
        builder.header(*name, *value)
    });
    builder.body(Body::empty()).unwrap()
}

/// What the server answers at `request`, served as `run_http` serves it.
async fn answer(
    mcp: &FastMCP,
    config: &HttpConfig,
    request: Request<Body>,
) -> axum::response::Response {
    let guard = super::super::guard(config, &config.host);
    let routes = Routes::new(mcp, config, guard.clone()).unwrap();
    let service = mcp.http_service_with(config).unwrap();
    endpoint(service, config.path.as_str().into(), routes, request).await
}

async fn text(response: axum::response::Response) -> (StatusCode, HeaderMap, String) {
    let (parts, body) = response.into_parts();
    let body = to_bytes(body, usize::MAX).await.unwrap();
    (
        parts.status,
        parts.headers,
        String::from_utf8(body.to_vec()).unwrap(),
    )
}

async fn fetched(request: Request<Body>) -> (StatusCode, HeaderMap, String) {
    text(answer(&carded(), &HttpConfig::default(), request).await).await
}

#[tokio::test]
async fn the_card_describes_the_server_and_its_endpoint() {
    let (status, _, body) = fetched(get("/mcp/server-card", &[])).await;

    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        serde_json::from_str::<Value>(&body).unwrap(),
        json!({
            "$schema": SCHEMA_URL,
            "name": "com.example/weather",
            "version": "1.2.3",
            "description": "Forecasts.",
            "remotes": [{
                "type": "streamable-http",
                "url": "http://localhost:8000/mcp",
                "supportedProtocolVersions": ["2026-07-28"],
            }],
        })
    );
}

#[tokio::test]
async fn the_card_has_the_headers_a_browser_and_a_cache_need() {
    let (_, headers, body) = fetched(get("/mcp/server-card", &[])).await;
    let header = |name: &str| headers.get(name).unwrap().to_str().unwrap().to_owned();

    assert_eq!(header("content-type"), MEDIA_TYPE);
    assert_eq!(header("content-length"), body.len().to_string());
    assert_eq!(header("cache-control"), "public, max-age=3600");
    assert_eq!(header("access-control-allow-origin"), "*");
    assert_eq!(header("access-control-allow-methods"), "GET");
    assert_eq!(
        header("access-control-allow-headers"),
        "Content-Type, If-None-Match"
    );
    assert_eq!(header("access-control-expose-headers"), "ETag");
    assert_eq!(header("vary"), "Host");
    assert!(header("etag").starts_with('"'));
}

#[tokio::test]
async fn the_card_names_the_url_that_the_configuration_sets_without_varying_on_host() {
    let mcp = server().server_card(
        ServerCardConfig::new("com.example/weather", "Forecasts.").url("https://example.com/mcp"),
    );
    let response = answer(&mcp, &HttpConfig::default(), get("/mcp/server-card", &[])).await;

    let (_, headers, body) = text(response).await;

    let card: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(card["remotes"][0]["url"], "https://example.com/mcp");
    assert!(headers.get("vary").is_none());
}

#[tokio::test]
async fn the_card_matches_what_server_discover_reports() {
    let mcp = carded();
    let discover = json!({"jsonrpc": "2.0", "id": 1, "method": "server/discover", "params": {"_meta": meta()}});
    let request = super::post(
        "localhost",
        &discover,
        &[
            ("mcp-protocol-version", "2026-07-28"),
            ("mcp-method", "server/discover"),
        ],
    );
    let service = mcp.http_service().unwrap();
    let (status, discovered) = super::send(service, request).await;
    let discovered = discovered.trim_start_matches("data: ").trim();
    let discovered: Value = serde_json::from_str(discovered.lines().next().unwrap()).unwrap();
    let discovered = &discovered["result"];

    let (_, _, card) =
        text(answer(&mcp, &HttpConfig::default(), get("/mcp/server-card", &[])).await).await;
    let card: Value = serde_json::from_str(&card).unwrap();

    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        card["version"],
        discovered["_meta"]["io.modelcontextprotocol/serverInfo"]["version"]
    );
    assert_eq!(
        card["remotes"][0]["supportedProtocolVersions"],
        discovered["supportedVersions"]
    );
}

#[tokio::test]
async fn a_running_service_serves_the_card_of_the_servers_current_version() {
    let mcp = carded();
    let service = mcp.http_service().unwrap();
    let card = |service: &super::HttpService| {
        let request = get("/server-card", &[]);
        let response = service.clone().oneshot(request);
        async move { text(response.await.unwrap().map(Body::new)).await }
    };

    let before = card(&service).await;
    let _ = mcp.version("9.9.9");
    let after = card(&service).await;

    assert_ne!(before.1["etag"], after.1["etag"]);
    assert!(after.2.contains(r#""version":"9.9.9""#), "{}", after.2);
}

#[tokio::test]
async fn the_etag_is_the_same_for_the_same_card() {
    let (_, first, _) = fetched(get("/mcp/server-card", &[])).await;
    let (_, second, _) = fetched(get("/mcp/server-card", &[])).await;

    assert_eq!(first["etag"], second["etag"]);
}

#[rstest]
#[case::strong("")]
#[case::weak("W/")]
#[tokio::test]
async fn a_matching_etag_gets_304_without_a_body(#[case] prefix: &str) {
    let (_, headers, _) = fetched(get("/mcp/server-card", &[])).await;
    let etag = format!("{prefix}{}", headers["etag"].to_str().unwrap());

    let (status, headers_304, body) =
        fetched(get("/mcp/server-card", &[("if-none-match", &etag)])).await;

    assert_eq!((status, body.as_str()), (StatusCode::NOT_MODIFIED, ""));
    assert_eq!(headers_304["etag"], headers["etag"]);
    assert_eq!(headers_304["access-control-allow-origin"], "*");
}

#[rstest]
#[case::wildcard("*", StatusCode::NOT_MODIFIED)]
#[case::other_tag("\"nope\"", StatusCode::OK)]
#[case::among_others("\"nope\", *", StatusCode::NOT_MODIFIED)]
#[tokio::test]
async fn if_none_match_is_compared_with_the_etag(
    #[case] value: &str,
    #[case] expected: StatusCode,
) {
    let (status, _, _) = fetched(get("/mcp/server-card", &[("if-none-match", value)])).await;

    assert_eq!(status, expected);
}

#[rstest]
#[case::no_header(None, StatusCode::OK)]
#[case::any(Some("*/*"), StatusCode::OK)]
#[case::the_card_type(Some("application/mcp-server-card+json"), StatusCode::OK)]
#[case::json(Some("application/json"), StatusCode::OK)]
#[case::a_list_with_parameters(Some("text/html, application/json;q=0.9"), StatusCode::OK)]
#[case::html_only(Some("text/html"), StatusCode::NOT_ACCEPTABLE)]
#[tokio::test]
async fn the_accept_header_must_allow_the_card_or_json(
    #[case] accept: Option<&str>,
    #[case] expected: StatusCode,
) {
    let headers: Vec<_> = accept
        .map(|accept| ("accept", accept))
        .into_iter()
        .collect();

    let (status, _, _) = fetched(get("/mcp/server-card", &headers)).await;

    assert_eq!(status, expected);
}

#[tokio::test]
async fn head_gets_the_headers_without_the_body() {
    let (status, headers, body) = fetched(request(Method::HEAD, "/mcp/server-card", &[])).await;
    let (_, get_headers, get_body) = fetched(get("/mcp/server-card", &[])).await;

    assert_eq!((status, body.as_str()), (StatusCode::OK, ""));
    assert_eq!(
        headers["content-length"],
        get_body.len().to_string().as_str()
    );
    assert_eq!(headers["etag"], get_headers["etag"]);
}

#[tokio::test]
async fn a_preflight_gets_the_cors_headers() {
    let config = HttpConfig::default().host("0.0.0.0");
    let preflight = request(
        Method::OPTIONS,
        "/mcp/server-card",
        &[
            ("host", "api.example.com"),
            ("origin", "https://app.example.com"),
            ("access-control-request-method", "GET"),
        ],
    );

    let (status, headers, _) = text(answer(&carded(), &config, preflight).await).await;

    assert_eq!(status, StatusCode::NO_CONTENT);
    assert_eq!(headers["access-control-allow-origin"], "*");
    assert_eq!(
        headers["access-control-allow-headers"],
        "Content-Type, If-None-Match"
    );
}

#[tokio::test]
async fn another_method_gets_405_with_the_allowed_methods() {
    let (status, headers, _) = fetched(request(Method::POST, "/mcp/server-card", &[])).await;

    assert_eq!(status, StatusCode::METHOD_NOT_ALLOWED);
    assert_eq!(headers["allow"], "GET, HEAD, OPTIONS");
}

#[rstest]
#[case::default_path("/mcp", "/mcp/server-card")]
#[case::other_path("/api/mcp", "/api/mcp/server-card")]
#[case::trailing_slash("/api/", "/api/server-card")]
#[case::root("/", "/server-card")]
#[tokio::test]
async fn the_card_is_at_the_endpoint_path_plus_server_card(#[case] path: &str, #[case] card: &str) {
    let config = HttpConfig::default().path(path);

    let response = answer(&carded(), &config, get(card, &[])).await;

    assert_eq!(response.status(), StatusCode::OK);
}

#[tokio::test]
async fn no_card_is_served_unless_the_server_has_one() {
    let response = answer(
        &server(),
        &HttpConfig::default(),
        get("/mcp/server-card", &[]),
    )
    .await;

    assert_eq!(response.status(), StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn the_card_needs_no_bearer_token_but_the_endpoint_does() {
    let mcp = carded().auth(TableProvider::default().with("good", "client", &[]));
    let config = HttpConfig::default();

    let card = answer(&mcp, &config, get("/mcp/server-card", &[])).await;
    let mcp_status = answer(&mcp, &config, super::list_tools("localhost", None)).await;

    assert_eq!(card.status(), StatusCode::OK);
    assert_eq!(mcp_status.status(), StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn the_card_works_beside_the_auth_routes() {
    let provider =
        TableProvider::default().route("/.well-known/oauth-protected-resource/mcp", true);
    let mcp = carded().auth(provider);
    let config = HttpConfig::default();

    let metadata = answer(
        &mcp,
        &config,
        get("/.well-known/oauth-protected-resource/mcp", &[]),
    )
    .await;
    let card = answer(&mcp, &config, get("/mcp/server-card", &[])).await;

    assert_eq!(
        (metadata.status(), card.status()),
        (StatusCode::OK, StatusCode::OK)
    );
}

#[rstest]
#[case::loopback_host("localhost", None, StatusCode::OK)]
#[case::other_host("evil.example", None, StatusCode::MISDIRECTED_REQUEST)]
#[case::loopback_origin("localhost", Some("http://localhost:3000"), StatusCode::OK)]
#[case::other_origin("localhost", Some("https://app.example.com"), StatusCode::FORBIDDEN)]
#[tokio::test]
async fn on_a_loopback_bind_the_card_gets_pythons_host_and_origin_checks(
    #[case] host: &str,
    #[case] origin: Option<&str>,
    #[case] expected: StatusCode,
) {
    let mut request = get("/mcp/server-card", &[]);
    request.headers_mut().insert("host", host.parse().unwrap());
    if let Some(origin) = origin {
        request
            .headers_mut()
            .insert("origin", origin.parse().unwrap());
    }

    let (status, _, _) = fetched(request).await;

    assert_eq!(status, expected);
}

#[tokio::test]
async fn on_a_public_bind_a_page_on_another_origin_may_read_the_card() {
    let config = HttpConfig::default().host("0.0.0.0");
    let mcp = carded();
    let request = request(
        Method::GET,
        "/mcp/server-card",
        &[
            ("host", "api.example.com"),
            ("origin", "https://app.example.com"),
        ],
    );

    let response = answer(&mcp, &config, request).await;

    assert_eq!(response.status(), StatusCode::OK);
}

#[tokio::test]
async fn a_mounted_service_serves_the_card_under_its_prefix() {
    let service = carded().http_service_with(&HttpConfig::default()).unwrap();
    let app = Router::new().nest_service("/mcp", service);

    let response = app.oneshot(get("/mcp/server-card", &[])).await.unwrap();

    assert_eq!(response.status(), StatusCode::OK);
    let (_, _, body) = text(response).await;
    assert!(
        body.contains(r#""url":"http://localhost:8000/mcp""#),
        "{body}"
    );
}

#[rstest]
#[case::name(ServerCardConfig::new("weather", "Forecasts."))]
#[case::description(ServerCardConfig::new("com.example/weather", ""))]
#[case::url(ServerCardConfig::new("com.example/weather", "Forecasts.").url("/mcp"))]
#[test]
fn a_configuration_that_cannot_make_a_valid_card_fails_before_serving(
    #[case] config: ServerCardConfig,
) {
    let error = server().server_card(config).http_service().unwrap_err();

    assert!(matches!(error, Error::InvalidServerCard(_)), "{error}");
}

#[rstest]
#[case::space("a b")]
#[case::path("evil.example/a")]
#[case::query("evil.example?x=1")]
#[case::user_info("user@evil.example")]
#[case::empty("")]
#[tokio::test]
async fn a_host_that_is_not_an_authority_gets_400_instead_of_a_card(#[case] host: &str) {
    let mut request = get("/mcp/server-card", &[]);
    request.headers_mut().insert("host", host.parse().unwrap());
    let config = HttpConfig::default().host("0.0.0.0");

    let response = answer(&carded(), &config, request).await;

    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
}

#[rstest]
#[case::name("example.com", "http://example.com/mcp")]
#[case::port("example.com:8443", "http://example.com:8443/mcp")]
#[case::ipv6("[::1]:8000", "http://[::1]:8000/mcp")]
#[tokio::test]
async fn a_well_formed_host_is_named_in_the_card(#[case] host: &str, #[case] url: &str) {
    let mut request = get("/mcp/server-card", &[]);
    request.headers_mut().insert("host", host.parse().unwrap());
    let config = HttpConfig::default().host("0.0.0.0");

    let (_, _, body) = text(answer(&carded(), &config, request).await).await;

    let card: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(card["remotes"][0]["url"], url);
}

#[tokio::test]
async fn a_configured_url_makes_the_host_irrelevant() {
    let mcp = server().server_card(
        ServerCardConfig::new("com.example/weather", "Forecasts.").url("https://example.com/mcp"),
    );
    let mut request = get("/mcp/server-card", &[]);
    request.headers_mut().insert("host", "a b".parse().unwrap());
    let config = HttpConfig::default().host("0.0.0.0");

    let response = answer(&mcp, &config, request).await;

    assert_eq!(response.status(), StatusCode::OK);
}

#[tokio::test]
async fn forwarding_headers_do_not_change_the_url() {
    let forwarded = [
        ("x-forwarded-proto", "https"),
        ("x-forwarded-host", "evil.example"),
    ];

    let (_, _, body) = fetched(get("/mcp/server-card", &forwarded)).await;

    assert!(
        body.contains(r#""url":"http://localhost:8000/mcp""#),
        "{body}"
    );
}

#[tokio::test]
async fn an_endpoint_path_that_ends_in_the_card_suffix_is_refused_when_there_is_a_card() {
    let config = HttpConfig::default().path("/api/server-card");

    let error = carded().http_service_with(&config).unwrap_err();

    assert!(matches!(error, Error::InvalidRoute { .. }), "{error}");
}

#[tokio::test]
async fn a_mounted_service_answers_the_card_only_at_the_suffix_itself() {
    let service = carded().http_service_with(&HttpConfig::default()).unwrap();
    let app = Router::new().nest_service("/mcp", service);

    let response = app.oneshot(get("/mcp/a/b/server-card", &[])).await.unwrap();

    assert_ne!(response.status(), StatusCode::OK);
}

#[rstest]
#[case::refused_by_q0("application/json;q=0", StatusCode::NOT_ACCEPTABLE)]
#[case::card_type_refused("application/mcp-server-card+json; q=0", StatusCode::NOT_ACCEPTABLE)]
#[case::upper_case("Application/JSON", StatusCode::OK)]
#[case::wildcard_with_q("text/html, application/*;q=0.1", StatusCode::OK)]
#[case::q_zero_then_wildcard("application/json;q=0, */*", StatusCode::OK)]
#[tokio::test]
async fn accept_is_read_by_media_type_and_quality(
    #[case] accept: &str,
    #[case] expected: StatusCode,
) {
    let (status, _, _) = fetched(get("/mcp/server-card", &[("accept", accept)])).await;

    assert_eq!(status, expected);
}
