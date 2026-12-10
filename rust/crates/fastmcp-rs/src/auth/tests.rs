use std::{collections::HashMap, sync::Arc};

use axum::{
    body::{Body, to_bytes},
    http::{HeaderValue, Request, StatusCode, header},
    routing::get,
};
use rstest::rstest;
use serde_json::{Value, json};
use tower::ServiceExt;

use super::{AuthProvider, AuthRoute, DynAuthProvider, VerifyError};
use crate::{
    AccessToken, Context, FastMCP, server::logs::Logs, tools::Tool, transport::HttpConfig,
};

/// A provider with a fixed table of tokens, for the tests of the bearer
/// check and the routes.  The token `down` is [`VerifyError::Unavailable`].
#[derive(Clone, Debug, Default)]
pub(crate) struct TableProvider {
    pub(crate) tokens: HashMap<String, AccessToken>,
    pub(crate) required: Vec<String>,
    pub(crate) challenge: Option<Vec<String>>,
    pub(crate) resource_base: Option<String>,
    /// Each route's path and whether it is public.
    pub(crate) routes: Vec<(String, bool)>,
}

impl TableProvider {
    /// A provider that accepts `token` as client `client` with `scopes`.
    pub(crate) fn with(mut self, token: &str, client: &str, scopes: &[&str]) -> Self {
        let scopes = scopes.iter().map(|s| (*s).to_owned());
        self.tokens
            .insert(token.to_owned(), AccessToken::new(token, client, scopes));
        self
    }

    pub(crate) fn requiring(mut self, scopes: &[&str]) -> Self {
        self.required = scopes.iter().map(|s| (*s).to_owned()).collect();
        self
    }

    pub(crate) fn route(mut self, path: &str, public: bool) -> Self {
        self.routes.push((path.to_owned(), public));
        self
    }
}

impl AuthProvider for TableProvider {
    fn verify_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send {
        let verified = if token == "down" {
            Err(VerifyError::unavailable("the verifier is down"))
        } else {
            let found = self.tokens.get(token).cloned();
            found.ok_or_else(|| VerifyError::invalid("not in the table"))
        };
        std::future::ready(verified)
    }

    fn required_scopes(&self) -> Vec<String> {
        self.required.clone()
    }

    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        let required = required.map_or_else(|| self.required.clone(), <[String]>::to_vec);
        self.challenge.clone().unwrap_or(required)
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        let base = self.resource_base.as_ref()?;
        Some(format!("{base}{mcp_path}"))
    }

    fn routes(&self, _: &str) -> Vec<AuthRoute> {
        let route = |(path, public): &(String, bool)| {
            let body = format!("served {path}");
            let handler = get(move || async move { body });
            if *public {
                AuthRoute::public(path, handler)
            } else {
                AuthRoute::new(path, handler)
            }
        };
        self.routes.iter().map(route).collect()
    }
}

/// A provider with only the required method, to test the defaults.
struct Minimal;

impl AuthProvider for Minimal {
    fn verify_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send {
        std::future::ready(Ok(AccessToken::new(token, "minimal", [])))
    }
}

#[test]
fn a_route_keeps_its_path_and_whether_it_is_public() {
    let handler = get(|| async { "ok" });
    let private = AuthRoute::new("/token", handler.clone());
    let public = AuthRoute::public("/.well-known/x", handler);

    assert_eq!(
        (
            private.path(),
            private.is_public(),
            public.path(),
            public.is_public()
        ),
        ("/token", false, "/.well-known/x", true)
    );
}

#[tokio::test]
async fn a_route_serves_its_handler() {
    let route = AuthRoute::new("/token", get(|| async { "ok" }));
    let request = Request::get("/").body(Body::empty()).unwrap();

    let response = route.handler().clone().oneshot(request).await.unwrap();

    assert_eq!(response.status(), StatusCode::OK);
}

#[tokio::test]
async fn the_defaults_require_nothing_and_serve_nothing() {
    let provider = Minimal;
    let required = ["read".to_owned()];

    assert_eq!(
        (
            provider.required_scopes(),
            provider.scopes_supported(),
            provider.challenge_scopes(None),
            provider.challenge_scopes(Some(&required)),
            provider.resource_url("/mcp"),
            provider.routes("/mcp").len(),
            provider.well_known_routes("/mcp").len(),
        ),
        (
            Vec::<String>::new(),
            Vec::<String>::new(),
            Vec::<String>::new(),
            vec!["read".to_owned()],
            None,
            0,
            0
        )
    );
    assert_eq!(
        provider.verify_token("t").await.unwrap().client_id,
        "minimal"
    );
}

#[test]
fn the_default_descriptor_names_the_type() {
    let expected = json!({"provider": "fastmcp::auth::tests::Minimal"});

    assert_eq!(Value::Object(Minimal.source_descriptor()), expected);
}

#[test]
fn the_default_scopes_supported_are_the_required_scopes() {
    let provider = TableProvider::default().requiring(&["read"]);

    assert_eq!(provider.scopes_supported(), ["read"]);
}

#[test]
fn well_known_routes_are_the_routes_under_well_known() {
    let provider = TableProvider::default()
        .route("/.well-known/oauth-protected-resource/mcp", true)
        .route("/token", false);

    let paths: Vec<String> = provider
        .well_known_routes("/mcp")
        .iter()
        .map(|route| route.path().to_owned())
        .collect();

    assert_eq!(paths, ["/.well-known/oauth-protected-resource/mcp"]);
}

fn table() -> TableProvider {
    TableProvider {
        challenge: Some(vec!["api://read".to_owned()]),
        resource_base: Some("https://api.example.com".to_owned()),
        ..TableProvider::default()
    }
    .with("good", "client-1", &["read"])
    .requiring(&["read"])
    .route("/.well-known/x", true)
    .route("/token", false)
}

#[tokio::test]
async fn a_dyn_provider_delegates_every_method() {
    let direct = table();
    let wrapped = DynAuthProvider::new(table());
    let paths = |routes: Vec<AuthRoute>| -> Vec<String> {
        routes.iter().map(|r| r.path().to_owned()).collect()
    };

    assert_eq!(
        (
            wrapped.required_scopes(),
            wrapped.scopes_supported(),
            wrapped.challenge_scopes(None),
            wrapped.resource_url("/mcp"),
            paths(wrapped.routes("/mcp")),
            paths(wrapped.well_known_routes("/mcp")),
            wrapped.source_descriptor(),
        ),
        (
            direct.required_scopes(),
            direct.scopes_supported(),
            direct.challenge_scopes(None),
            direct.resource_url("/mcp"),
            paths(direct.routes("/mcp")),
            paths(direct.well_known_routes("/mcp")),
            direct.source_descriptor(),
        )
    );
    assert_eq!(
        wrapped.verify_token("good").await.unwrap().client_id,
        "client-1"
    );
}

#[test]
fn a_dyn_provider_is_not_wrapped_twice() {
    let once = DynAuthProvider::new(Minimal);
    let twice = DynAuthProvider::new(once.clone());

    assert!(Arc::ptr_eq(&once.0, &twice.0));
    assert!(twice.is::<Minimal>());
    assert!(!twice.is::<TableProvider>());
}

#[test]
fn a_dyn_provider_debugs_without_its_contents() {
    assert_eq!(
        format!("{:?}", DynAuthProvider::new(Minimal)),
        "DynAuthProvider(..)"
    );
}

#[test]
fn verify_errors_say_what_went_wrong() {
    let invalid = VerifyError::invalid("expired");
    let unavailable = VerifyError::unavailable("the endpoint is down");

    assert_eq!(
        (
            invalid.to_string(),
            unavailable.to_string(),
            std::error::Error::source(&unavailable).map(ToString::to_string),
        ),
        (
            "invalid token: expired".to_owned(),
            "token verification unavailable: the endpoint is down".to_owned(),
            Some("the endpoint is down".to_owned()),
        )
    );
}

async fn body_of(response: axum::response::Response) -> (StatusCode, String) {
    let status = response.status();
    let body = to_bytes(response.into_body(), usize::MAX).await.unwrap();
    (status, String::from_utf8(body.to_vec()).unwrap())
}

// A route's public flag applies to its own handler alone, so two routes
// at one path, which would leave one of them unserved or serve one with
// the other's checks, are a configuration error.  A path that the HTTP
// router reads as a capture or a wildcard is too, since serving it would
// panic.
#[rstest]
#[case::two_routes_at_one_path(
    &[("/.well-known/x", true), ("/.well-known/x", false)],
    "auth route /.well-known/x: two routes have this path"
)]
#[case::relative(&[("token", false)], "auth route token: the path does not start with /")]
#[case::colon_segment(
    &[("/:tenant/token", false)],
    "auth route /:tenant/token: a path segment starts with : or *, which the router reads as a capture"
)]
#[case::star_segment(
    &[("/files/*rest", false)],
    "auth route /files/*rest: a path segment starts with : or *, which the router reads as a capture"
)]
#[case::braces(
    &[("/{tenant}/token", false)],
    "auth route /{tenant}/token: the path has { or }, which the router reads as a capture"
)]
fn routes_the_router_cannot_serve_are_refused(
    #[case] routes: &[(&str, bool)],
    #[case] message: &str,
) {
    let provider = routes
        .iter()
        .fold(TableProvider::default(), |p, (path, public)| {
            p.route(path, *public)
        });
    let server = FastMCP::new("s").auth(provider);

    let error = server.auth_routes(&HttpConfig::default()).unwrap_err();

    assert_eq!(error.to_string(), message);
}

#[tokio::test]
async fn a_server_without_a_provider_has_no_auth_routes() {
    let app = FastMCP::new("s")
        .auth_routes(&HttpConfig::default())
        .unwrap();
    let request = Request::get("/.well-known/x").body(Body::empty()).unwrap();

    let response = app.oneshot(request).await.unwrap();

    assert_eq!(response.status(), StatusCode::NOT_FOUND);
}

// The bearer check, through the HTTP service with no Host and Origin checks.

fn meta() -> Value {
    json!({
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
        "io.modelcontextprotocol/clientCapabilities": {},
    })
}

/// A `tools/call` of `whoami` with `authorization` headers, sent to `target`.
fn whoami(target: &str, authorization: &[&[u8]]) -> Request<Body> {
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {"_meta": meta(), "name": "whoami", "arguments": {}},
    });
    let mut builder = Request::post(target)
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/call")
        .header("mcp-name", "whoami");
    for value in authorization {
        let value = HeaderValue::from_bytes(value).unwrap();
        builder = builder.header(header::AUTHORIZATION, value);
    }
    builder.body(Body::from(body.to_string())).unwrap()
}

/// A server whose `whoami` tool returns the client ID of the request's
/// access token, protected by `provider`.
fn protected(provider: impl AuthProvider) -> FastMCP {
    let tool = Tool::new("whoami", |ctx: Context, _: Value| async move {
        ctx.access_token()
            .map_or_else(|| "no token".to_owned(), |token| token.client_id)
    });
    FastMCP::new("s").tool(tool).auth(provider)
}

/// The status, `WWW-Authenticate`, `Content-Type`, and body of the answer to
/// `request`.
async fn answer(
    server: &FastMCP,
    request: Request<Body>,
) -> (StatusCode, Option<String>, Option<String>, String) {
    let service = server.http_service().unwrap();
    let response = service.oneshot(request).await.unwrap();
    let text = |name| {
        let value = response.headers().get(name);
        value.map(|v: &HeaderValue| v.to_str().unwrap().to_owned())
    };
    let (challenge, content_type) = (text(header::WWW_AUTHENTICATE), text(header::CONTENT_TYPE));
    let (status, body) = body_of(response.map(Body::new)).await;
    (status, challenge, content_type, body)
}

const INVALID: &str = r#"{"error": "invalid_token", "error_description": "Authentication failed. The provided bearer token is invalid, expired, or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client and reconnect. Your client should automatically re-register and obtain new tokens."}"#;

const INVALID_CHALLENGE: &str = r#"Bearer error="invalid_token", error_description="Authentication failed. The provided bearer token is invalid, expired, or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client and reconnect. Your client should automatically re-register and obtain new tokens.", scope="read""#;

fn verifier() -> TableProvider {
    TableProvider::default()
        .with("good", "client-1", &["read"])
        .with("narrow", "client-1", &[])
        .requiring(&["read"])
}

#[rstest]
#[case::no_authorization(&[], StatusCode::UNAUTHORIZED, r#"Bearer scope="read""#, "")]
#[case::basic(&["Basic dXNlcjpwYXNz"], StatusCode::UNAUTHORIZED, r#"Bearer scope="read""#, "")]
#[case::scheme_alone(&["Bearer"], StatusCode::UNAUTHORIZED, r#"Bearer scope="read""#, "")]
#[case::unknown(&["Bearer nope"], StatusCode::UNAUTHORIZED, INVALID_CHALLENGE, INVALID)]
#[case::bearer_second(
    &["Basic dXNlcjpwYXNz", "Bearer good"],
    StatusCode::UNAUTHORIZED,
    INVALID_CHALLENGE,
    INVALID
)]
#[case::narrow(
    &["bearer narrow"],
    StatusCode::FORBIDDEN,
    r#"Bearer error="insufficient_scope", error_description="Required scope: read", scope="read""#,
    r#"{"error": "insufficient_scope", "error_description": "Required scope: read"}"#
)]
#[tokio::test]
async fn a_request_without_a_good_token_is_refused_as_python_refuses_it(
    #[case] authorization: &[&str],
    #[case] status: StatusCode,
    #[case] challenge: &str,
    #[case] body: &str,
) {
    let server = protected(verifier());

    let values: Vec<&[u8]> = authorization.iter().map(|s| s.as_bytes()).collect();

    let (got, got_challenge, _, got_body) = answer(&server, whoami("/mcp", &values)).await;

    assert_eq!(
        (got, got_challenge.as_deref(), got_body.as_str()),
        (status, Some(challenge), body)
    );
}

#[tokio::test]
async fn a_token_that_is_not_utf8_is_invalid() {
    let server = protected(verifier());

    let (status, _, _, body) = answer(&server, whoami("/mcp", &[b"Bearer \xff\xfe"])).await;

    assert_eq!((status, body.as_str()), (StatusCode::UNAUTHORIZED, INVALID));
}

#[tokio::test]
async fn a_missing_token_gets_an_empty_body_with_its_length() {
    let service = protected(verifier()).http_service().unwrap();

    let response = service.oneshot(whoami("/mcp", &[])).await.unwrap();

    assert_eq!(response.headers()[header::CONTENT_LENGTH], "0");
}

#[tokio::test]
async fn a_token_in_the_query_string_is_ignored() {
    let server = protected(verifier());

    let (status, ..) = answer(&server, whoami("/mcp?access_token=good", &[])).await;

    assert_eq!(status, StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn a_verified_token_reaches_the_tool() {
    let server = protected(verifier());

    let (status, _, _, body) = answer(&server, whoami("/mcp", &[b"Bearer good"])).await;

    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains("client-1"), "{body}");
}

#[tokio::test]
async fn a_tool_called_in_memory_has_no_access_token() {
    let server = protected(verifier());
    let client = crate::client::Client::connect(&server).await.unwrap();

    let result = client.call_tool("whoami", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(result.text(), Some("no token"));
}

#[tokio::test]
async fn an_unavailable_verifier_answers_500() {
    let server = protected(verifier());

    let answer = answer(&server, whoami("/mcp", &[b"Bearer down"])).await;

    assert_eq!(
        answer,
        (
            StatusCode::INTERNAL_SERVER_ERROR,
            None,
            Some("text/plain; charset=utf-8".to_owned()),
            "Internal Server Error".to_owned()
        )
    );
}

fn expiring(expires_at: i64) -> TableProvider {
    let mut provider = verifier();
    provider.tokens.get_mut("good").unwrap().expires_at = Some(expires_at);
    provider
}

#[rstest]
#[case::expired(1, StatusCode::UNAUTHORIZED)]
#[case::zero_means_none(0, StatusCode::OK)]
#[case::far_off(i64::MAX, StatusCode::OK)]
#[tokio::test]
async fn an_expired_token_is_refused(#[case] expires_at: i64, #[case] expected: StatusCode) {
    let server = protected(expiring(expires_at));

    let (status, ..) = answer(&server, whoami("/mcp", &[b"Bearer good"])).await;

    assert_eq!(status, expected);
}

#[rstest]
#[case::served(
    Some("/.well-known/oauth-protected-resource/mcp"),
    r#"Bearer resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp""#
)]
#[case::not_served(None, "Bearer")]
#[case::another_path(Some("/.well-known/oauth-protected-resource"), "Bearer")]
#[tokio::test]
async fn the_challenge_names_the_metadata_only_when_a_route_serves_it(
    #[case] route: Option<&str>,
    #[case] expected: &str,
) {
    let mut provider = TableProvider {
        resource_base: Some("https://api.example.com".to_owned()),
        ..TableProvider::default()
    };
    if let Some(path) = route {
        provider = provider.route(path, true);
    }
    let server = protected(provider);

    let (_, challenge, ..) = answer(&server, whoami("/mcp", &[])).await;

    assert_eq!(challenge.as_deref(), Some(expected));
}

#[tokio::test]
async fn a_resource_url_without_a_metadata_url_names_no_metadata() {
    let provider = TableProvider {
        resource_base: Some("not a url".to_owned()),
        ..TableProvider::default()
    };
    let server = protected(provider);

    let (_, challenge, ..) = answer(&server, whoami("/mcp", &[])).await;

    assert_eq!(challenge.as_deref(), Some("Bearer"));
}

#[tokio::test]
async fn a_quote_in_a_scope_cannot_add_a_parameter() {
    let provider = TableProvider::default().requiring(&[r#"read", error="injected"#, r"a\b"]);
    let server = protected(provider);

    let (_, challenge, ..) = answer(&server, whoami("/mcp", &[])).await;

    assert_eq!(
        challenge.as_deref(),
        Some(r#"Bearer scope="read\", error=\"injected a\\b""#)
    );
}

#[tokio::test]
async fn a_scope_a_header_cannot_carry_gives_a_bare_challenge_and_a_warning() {
    let (logs, _guard) = Logs::capture();
    let provider = TableProvider::default().requiring(&["read\nwrite"]);
    let server = protected(provider);

    let (status, challenge, ..) = answer(&server, whoami("/mcp", &[])).await;

    assert_eq!(
        (status, challenge.as_deref()),
        (StatusCode::UNAUTHORIZED, Some("Bearer"))
    );
    assert!(
        logs.messages()
            .iter()
            .any(|m| m.contains("a byte a header cannot carry")),
        "{:?}",
        logs.messages()
    );
}

#[tokio::test]
async fn the_error_body_escapes_as_python_json_does() {
    let scope = "q\"b\\n\nr\rt\tb\u{8}f\u{c}\u{e9}\u{1f600}";
    let provider = TableProvider::default()
        .with("good", "client-1", &[])
        .requiring(&[scope]);
    let server = protected(provider);

    let (status, challenge, _, body) = answer(&server, whoami("/mcp", &[b"Bearer good"])).await;

    let expected = r#"{"error": "insufficient_scope", "error_description": "Required scope: q\"b\\n\nr\rt\tb\bf\f\u00e9\ud83d\ude00"}"#;
    assert_eq!(
        (status, challenge.as_deref(), body.as_str()),
        (StatusCode::FORBIDDEN, Some("Bearer"), expected)
    );
}
