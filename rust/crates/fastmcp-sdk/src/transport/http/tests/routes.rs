//! The routes that `FastMCP::route` adds beside the endpoint.

use axum::{
    Router,
    body::{Body, Bytes, to_bytes},
    http::{Method, Request, StatusCode},
    routing::{get, post},
};
use rstest::rstest;
use tower::ServiceExt;

use super::server;
use crate::{
    Error, FastMCP,
    auth::tests::TableProvider,
    transport::{
        HttpConfig, Route,
        card::ServerCardConfig,
        http::{Routes, endpoint, guard},
    },
};

fn health() -> Route {
    Route::new("/health", get(|| async { "ok" }))
}

fn status_page() -> Route {
    Route::public("/status", get(|| async { "up" }))
}

fn routed() -> FastMCP {
    server().route(health()).route(status_page())
}

fn request(method: Method, path: &str, host: &str, origin: Option<&str>) -> Request<Body> {
    let builder = Request::builder()
        .method(method)
        .uri(path)
        .header("host", host);
    let builder = match origin {
        Some(origin) => builder.header("origin", origin),
        None => builder,
    };
    builder.body(Body::empty()).unwrap()
}

/// What the server answers at `request`, served as `run_http` serves it.
async fn answer(
    mcp: &FastMCP,
    config: &HttpConfig,
    request: Request<Body>,
) -> axum::response::Response {
    let guard = guard(config, &config.host);
    let routes = Routes::new(mcp, config, guard.clone()).unwrap();
    let service = mcp.http_service_with(config).unwrap();
    endpoint(service, config.path.as_str().into(), routes, request).await
}

async fn status(mcp: &FastMCP, config: &HttpConfig, request: Request<Body>) -> StatusCode {
    answer(mcp, config, request).await.status()
}

#[rstest]
#[case::private(health(), "/health", false)]
#[case::public(status_page(), "/status", true)]
fn a_route_reports_its_path_and_whether_it_is_public(
    #[case] route: Route,
    #[case] path: &str,
    #[case] public: bool,
) {
    assert_eq!((route.path(), route.is_public()), (path, public));
}

#[tokio::test]
async fn a_route_answers_at_its_path() {
    let response = answer(
        &routed(),
        &HttpConfig::default(),
        request(Method::GET, "/health", "localhost", None),
    )
    .await;

    assert_eq!(response.status(), StatusCode::OK);
    let body = to_bytes(response.into_body(), usize::MAX).await.unwrap();
    assert_eq!(&body[..], b"ok");
}

#[rstest]
#[case::other_path(Method::GET, "/healthz", StatusCode::NOT_FOUND)]
#[case::longer_path(Method::GET, "/health/deep", StatusCode::NOT_FOUND)]
#[case::method_the_handler_lacks(Method::POST, "/health", StatusCode::METHOD_NOT_ALLOWED)]
#[tokio::test]
async fn only_the_exact_path_and_its_methods_are_served(
    #[case] method: Method,
    #[case] path: &str,
    #[case] expected: StatusCode,
) {
    let request = request(method, path, "localhost", None);

    assert_eq!(
        status(&routed(), &HttpConfig::default(), request).await,
        expected
    );
}

#[tokio::test]
async fn a_route_needs_no_bearer_token_but_the_endpoint_does() {
    let mcp = routed().auth(TableProvider::default().with("good", "client", &[]));
    let config = HttpConfig::default();

    let route = status(
        &mcp,
        &config,
        request(Method::GET, "/health", "localhost", None),
    )
    .await;
    let endpoint = status(&mcp, &config, super::list_tools("localhost", None)).await;

    assert_eq!(
        (route, endpoint),
        (StatusCode::OK, StatusCode::UNAUTHORIZED)
    );
}

#[rstest]
#[case::loopback_host("localhost", None, StatusCode::OK)]
#[case::other_host("evil.example", None, StatusCode::MISDIRECTED_REQUEST)]
#[case::other_origin("localhost", Some("https://app.example.com"), StatusCode::FORBIDDEN)]
#[tokio::test]
async fn a_route_gets_the_endpoints_host_and_origin_checks(
    #[case] host: &str,
    #[case] origin: Option<&str>,
    #[case] expected: StatusCode,
) {
    let request = request(Method::GET, "/health", host, origin);

    assert_eq!(
        status(&routed(), &HttpConfig::default(), request).await,
        expected
    );
}

// On a non-loopback bind with no settings, only reading a public route is
// open to a page on another origin.
#[rstest]
#[case::read_public(Method::GET, "/status", StatusCode::OK)]
#[case::head_public(Method::HEAD, "/status", StatusCode::OK)]
#[case::write_public(Method::POST, "/status", StatusCode::FORBIDDEN)]
#[case::read_private(Method::GET, "/health", StatusCode::FORBIDDEN)]
#[tokio::test]
async fn only_reading_a_public_route_is_open_to_another_origin(
    #[case] method: Method,
    #[case] path: &str,
    #[case] expected: StatusCode,
) {
    let config = HttpConfig::default().host("0.0.0.0");
    let request = request(
        method,
        path,
        "api.example.com",
        Some("https://app.example.com"),
    );

    assert_eq!(status(&routed(), &config, request).await, expected);
}

#[rstest]
#[case::no_slash("health")]
#[case::colon_capture("/items/:id")]
#[case::star_capture("/files/*rest")]
#[case::brace_capture("/items/{id}")]
#[case::the_endpoint("/mcp")]
#[case::the_endpoint_with_a_slash("/mcp/")]
#[tokio::test]
async fn a_route_that_cannot_be_served_is_an_error(#[case] path: &str) {
    let mcp = server().route(Route::new(path, get(|| async { "x" })));

    let error = mcp.custom_routes(&HttpConfig::default()).unwrap_err();

    assert!(matches!(error, Error::InvalidRoute { .. }), "{error}");
}

#[tokio::test]
async fn two_routes_with_one_path_are_an_error() {
    let mcp = server().route(health()).route(health());

    let error = mcp.custom_routes(&HttpConfig::default()).unwrap_err();

    assert_eq!(
        error.to_string(),
        "route /health: two routes have this path"
    );
}

#[tokio::test]
async fn a_route_at_an_auth_routes_path_is_an_error() {
    let provider = TableProvider::default().route("/health", true);
    let mcp = server().auth(provider).route(health());

    let error = mcp.custom_routes(&HttpConfig::default()).unwrap_err();

    assert_eq!(
        error.to_string(),
        "route /health: an auth route has this path"
    );
}

#[rstest]
#[case::with_a_card(true, true)]
#[case::without_one(false, false)]
fn the_cards_path_is_reserved_only_when_there_is_a_card(#[case] card: bool, #[case] refused: bool) {
    let route = Route::new("/mcp/server-card", get(|| async { "mine" }));
    let mcp = server().route(route);
    let mcp = if card {
        mcp.server_card(ServerCardConfig::new("com.example/weather", "Forecasts."))
    } else {
        mcp
    };

    let routes = mcp.custom_routes(&HttpConfig::default());

    assert_eq!(routes.is_err(), refused);
}

#[tokio::test]
async fn an_application_merges_the_routes_with_the_endpoint() {
    let config = HttpConfig::default();
    let mcp = routed();
    let app = Router::new()
        .nest_service("/mcp", mcp.http_service_with(&config).unwrap())
        .merge(mcp.custom_routes(&config).unwrap());

    let response = app
        .oneshot(request(Method::GET, "/health", "localhost", None))
        .await
        .unwrap();

    assert_eq!(response.status(), StatusCode::OK);
}

#[tokio::test]
async fn a_merged_route_gets_the_checks_of_the_config() {
    let config = HttpConfig::default();
    let app = routed().custom_routes(&config).unwrap();

    let response = app
        .oneshot(request(Method::GET, "/health", "evil.example", None))
        .await
        .unwrap();

    assert_eq!(response.status(), StatusCode::MISDIRECTED_REQUEST);
}

#[tokio::test]
async fn a_server_without_routes_merges_an_empty_router() {
    let app = server().custom_routes(&HttpConfig::default()).unwrap();

    let response = app
        .oneshot(request(Method::GET, "/health", "localhost", None))
        .await
        .unwrap();

    assert_eq!(response.status(), StatusCode::NOT_FOUND);
}

#[rstest]
#[case::within_the_limit(8, StatusCode::OK)]
#[case::over_the_limit(7, StatusCode::PAYLOAD_TOO_LARGE)]
#[tokio::test]
async fn the_body_limit_applies_to_handlers_that_read_the_body(
    #[case] limit: usize,
    #[case] expected: StatusCode,
) {
    let echo = Route::new(
        "/echo",
        post(|body: Bytes| async move { body.len().to_string() }),
    );
    let mcp = server().route(echo);
    let config = HttpConfig::default().max_request_body_bytes(limit);
    let request = Request::post("/echo")
        .header("host", "localhost")
        .body(Body::from("12345678"))
        .unwrap();

    assert_eq!(status(&mcp, &config, request).await, expected);
}

#[rstest]
#[case::with_a_slash("/mcp/server-card/")]
#[case::without("/mcp/server-card")]
fn the_cards_path_is_reserved_with_and_without_a_trailing_slash(#[case] path: &str) {
    let mcp = server()
        .server_card(ServerCardConfig::new("com.example/weather", "Forecasts."))
        .route(Route::new(path, get(|| async { "mine" })));

    assert!(mcp.custom_routes(&HttpConfig::default()).is_err());
}

#[test]
fn routes_that_differ_by_a_trailing_slash_conflict() {
    let mcp = server()
        .route(health())
        .route(Route::new("/health/", get(|| async { "x" })));

    let error = mcp.custom_routes(&HttpConfig::default()).unwrap_err();

    assert_eq!(
        error.to_string(),
        "route /health/: two routes have this path"
    );
}

#[test]
fn every_route_that_passes_can_be_merged_with_the_mounted_endpoint() {
    let config = HttpConfig::default();
    let mcp = routed().route(Route::new("/mcp/extra", get(|| async { "x" })));

    let merged = Router::new()
        .nest_service("/mcp", mcp.http_service_with(&config).unwrap())
        .merge(mcp.custom_routes(&config).unwrap());

    drop(merged);
}

struct Uploads;

impl crate::auth::AuthProvider for Uploads {
    fn verify_token(
        &self,
        _: &str,
    ) -> impl Future<Output = Result<crate::AccessToken, crate::auth::VerifyError>> + Send {
        std::future::ready(Err(crate::auth::VerifyError::invalid("no")))
    }

    fn routes(&self, _: &str) -> Vec<crate::auth::AuthRoute> {
        let echo = post(|body: Bytes| async move { body.len().to_string() });
        vec![crate::auth::AuthRoute::new("/register", echo)]
    }
}

#[rstest]
#[case::within_the_limit(8, StatusCode::OK)]
#[case::over_the_limit(7, StatusCode::PAYLOAD_TOO_LARGE)]
#[tokio::test]
async fn the_body_limit_applies_to_auth_routes(#[case] limit: usize, #[case] expected: StatusCode) {
    let mcp = server().auth(Uploads);
    let config = HttpConfig::default().max_request_body_bytes(limit);
    let request = Request::post("/register")
        .header("host", "localhost")
        .body(Body::from("12345678"))
        .unwrap();

    assert_eq!(status(&mcp, &config, request).await, expected);
}
