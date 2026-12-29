//! Where the server is stricter than Python `FastMCP` on purpose: `iss` in
//! redirects by default, the identity assertion grant for confidential
//! clients only by default, codes and tokens bound to this server's
//! resource, revocation without a `client_secret` member, and registration
//! that refuses redirect URIs the client's application type may not use,
//! stores no key sets, and reads at most 64 KiB.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::sync::Arc;

use axum::{
    Router,
    body::Body,
    http::{Request, StatusCode},
};
use base64::Engine as _;
use fastmcp::auth::AuthProvider as _;
use fastmcp_oauth::{
    AuthorizationServer, AuthorizationServerBuilder, ClientInfo, ClientRegistrationOptions,
    InMemoryOAuthProvider, JWT_BEARER_GRANT_TYPE, OAuthProvider as _,
};
use http_body_util::BodyExt as _;
use rstest::rstest;
use sha2::{Digest as _, Sha256};
use tower::ServiceExt as _;

const BASE: &str = "http://localhost:8000";
const REDIRECT: &str = "http://localhost:3000/callback";
const VERIFIER: &str = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";

type Provider = Arc<InMemoryOAuthProvider>;
type Server = AuthorizationServer<Provider>;

/// An in-memory provider that knows a public client, `public`, and two
/// confidential ones, `confidential` with `client_secret_post` and `basic`
/// with `client_secret_basic`, all allowed the identity assertion grant.
async fn provider() -> Provider {
    let provider = InMemoryOAuthProvider::new();
    let clients = [
        ("public", "none", None),
        ("confidential", "client_secret_post", Some("s3cret")),
        ("basic", "client_secret_basic", Some("b4sic")),
    ];
    for (id, method, secret) in clients {
        let mut client = ClientInfo::new(id);
        client.redirect_uris = Some(vec![REDIRECT.to_owned()]);
        client.token_endpoint_auth_method = Some(method.to_owned());
        client.client_secret = secret.map(str::to_owned);
        client.grant_types.push(JWT_BEARER_GRANT_TYPE.to_owned());
        provider.register_client(client).await.unwrap();
    }
    Arc::new(provider)
}

async fn builder() -> AuthorizationServerBuilder<Provider> {
    AuthorizationServer::builder(provider().await, BASE)
}

/// The server's routes as an application serving it at `/mcp` would
/// mount them.
fn router(server: &Server) -> Router {
    server
        .routes("/mcp")
        .into_iter()
        .fold(Router::new(), |router, route| {
            router.route(route.path(), route.handler().clone())
        })
}

struct Answer {
    status: StatusCode,
    location: String,
    body: String,
}

async fn send(router: &Router, method: &str, target: &str, body: impl Into<Body>) -> Answer {
    send_with(router, method, target, body, None).await
}

/// [`send`], with an `Authorization` header when one is given.
async fn send_with(
    router: &Router,
    method: &str,
    target: &str,
    body: impl Into<Body>,
    authorization: Option<&str>,
) -> Answer {
    let content_type = if target == "/register" {
        "application/json"
    } else {
        "application/x-www-form-urlencoded"
    };
    let mut request = Request::builder()
        .method(method)
        .uri(target)
        .header("content-type", content_type);
    if let Some(authorization) = authorization {
        request = request.header("authorization", authorization);
    }
    let request = request.body(body.into()).unwrap();
    let response = router.clone().oneshot(request).await.unwrap();
    let status = response.status();
    let location = response.headers().get("location");
    let location = location.map_or("", |l| l.to_str().unwrap()).to_owned();
    let body = response.into_body().collect().await.unwrap().to_bytes();
    Answer {
        status,
        location,
        body: String::from_utf8(body.to_vec()).unwrap(),
    }
}

/// The `/authorize` answer for the public client asking for `resource`.
async fn authorize(router: &Router, resource: Option<&str>) -> Answer {
    let challenge =
        base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(Sha256::digest(VERIFIER));
    let mut target = url::Url::parse("http://x/authorize").unwrap();
    target
        .query_pairs_mut()
        .append_pair("response_type", "code")
        .append_pair("client_id", "public")
        .append_pair("redirect_uri", REDIRECT)
        .append_pair("code_challenge", &challenge)
        .append_pair("code_challenge_method", "S256")
        .append_pair("state", "st");
    if let Some(resource) = resource {
        target.query_pairs_mut().append_pair("resource", resource);
    }
    let target = format!("/authorize?{}", target.query().unwrap());
    send(router, "GET", &target, "").await
}

/// The access token the public client gets for `resource`.
async fn access_token(router: &Router, resource: Option<&str>) -> String {
    let answer = authorize(router, resource).await;
    let location = url::Url::parse(&answer.location).unwrap();
    let code = location.query_pairs().find(|(k, _)| k == "code").unwrap().1;
    let body = format!(
        "grant_type=authorization_code&client_id=public&code={code}&code_verifier={VERIFIER}&redirect_uri={}",
        url::form_urlencoded::byte_serialize(REDIRECT.as_bytes()).collect::<String>()
    );
    let answer = send(router, "POST", "/token", body).await;
    let tokens: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
    tokens["access_token"].as_str().unwrap().to_owned()
}

#[tokio::test]
async fn redirects_carry_the_issuer_by_default() {
    let server = builder().await.build().unwrap();
    let router = router(&server);

    let answer = authorize(&router, None).await;

    let location = url::Url::parse(&answer.location).unwrap();
    let iss = location.query_pairs().find(|(k, _)| k == "iss").unwrap().1;
    assert_eq!(iss, "http://localhost:8000/");
}

#[tokio::test]
async fn the_metadata_advertises_the_issuer_parameter_by_default() {
    let server = builder().await.build().unwrap();

    let answer = send(
        &router(&server),
        "GET",
        "/.well-known/oauth-authorization-server",
        "",
    )
    .await;

    let metadata: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
    assert_eq!(
        metadata["authorization_response_iss_parameter_supported"],
        true
    );
}

#[rstest]
#[case::confidential_by_default(
    "client_id=confidential&client_secret=s3cret",
    false,
    "unsupported_grant_type"
)]
#[case::public_by_default("client_id=public", false, "unauthorized_client")]
#[case::public_when_allowed("client_id=public", true, "unsupported_grant_type")]
#[tokio::test]
async fn only_confidential_clients_present_identity_assertions_by_default(
    #[case] client: &str,
    #[case] public_allowed: bool,
    #[case] error: &str,
) {
    // The in-memory provider refuses every assertion with
    // unsupported_grant_type, so that error means the provider was asked.
    let server = builder()
        .await
        .identity_assertion(true)
        .identity_assertion_public_clients(public_allowed)
        .build()
        .unwrap();
    let grant = url::form_urlencoded::byte_serialize(JWT_BEARER_GRANT_TYPE.as_bytes());
    let body = format!(
        "{client}&grant_type={}&assertion=x",
        grant.collect::<String>()
    );

    let answer = send(&router(&server), "POST", "/token", body).await;

    let refusal: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
    assert_eq!(refusal["error"], error);
}

#[tokio::test]
async fn an_identity_assertion_for_another_resource_is_refused() {
    let server = builder().await.identity_assertion(true).build().unwrap();
    let router = router(&server);
    let grant = url::form_urlencoded::byte_serialize(JWT_BEARER_GRANT_TYPE.as_bytes());
    let body = format!(
        "client_id=confidential&client_secret=s3cret&grant_type={}&assertion=x&resource=https%3A%2F%2Felsewhere.example.com%2Fmcp",
        grant.collect::<String>()
    );

    let answer = send(&router, "POST", "/token", body).await;

    let refusal: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
    assert_eq!(
        (answer.status, refusal["error"].as_str()),
        (StatusCode::BAD_REQUEST, Some("invalid_target"))
    );
}

#[rstest]
#[case::no_resource(None)]
#[case::this_server(Some("http://localhost:8000/mcp"))]
#[case::this_server_with_a_slash(Some("http://localhost:8000/mcp/"))]
#[tokio::test]
async fn a_token_names_this_server_as_its_resource(#[case] resource: Option<&str>) {
    let server = builder().await.build().unwrap();
    let token = access_token(&router(&server), resource).await;

    let verified = server.verify_token(&token).await.unwrap();

    assert_eq!(
        verified.resource.as_deref(),
        Some("http://localhost:8000/mcp")
    );
}

#[rstest]
#[case::another_server("https://elsewhere.example.com/mcp")]
#[case::another_path("http://localhost:8000/other")]
#[tokio::test]
async fn authorization_for_another_resource_is_refused(#[case] resource: &str) {
    let server = builder().await.build().unwrap();

    let answer = authorize(&router(&server), Some(resource)).await;

    let location = url::Url::parse(&answer.location).unwrap();
    let error = location
        .query_pairs()
        .find(|(k, _)| k == "error")
        .unwrap()
        .1;
    assert_eq!(error, "invalid_target");
}

#[rstest]
#[case::no_resource(None)]
#[case::another_server(Some("https://elsewhere.example.com/mcp"))]
#[tokio::test]
async fn a_token_the_provider_issued_for_another_server_is_refused(#[case] resource: Option<&str>) {
    // Two servers share one provider, as servers that share a store do.
    let provider = provider().await;
    let ours = AuthorizationServer::builder(provider.clone(), BASE)
        .build()
        .unwrap();
    let _ = router(&ours);
    let theirs = AuthorizationServer::builder(provider.clone(), "https://elsewhere.example.com")
        .build()
        .unwrap();
    let token = access_token(&router(&theirs), resource).await;

    assert!(ours.verify_token(&token).await.is_err());
}

#[tokio::test]
async fn a_server_that_has_not_served_its_routes_refuses_tokens_for_a_resource() {
    let provider = provider().await;
    let issuing = AuthorizationServer::builder(provider.clone(), BASE)
        .build()
        .unwrap();
    let token = access_token(&router(&issuing), Some("http://localhost:8000/mcp")).await;
    // A second server over the same provider has served no routes, so it
    // does not know which resource it guards.
    let unserved = AuthorizationServer::builder(provider, BASE)
        .build()
        .unwrap();

    assert!(unserved.verify_token(&token).await.is_err());
}

#[tokio::test]
async fn a_public_client_revokes_without_a_client_secret_member() {
    let server = builder().await.revocation(true).build().unwrap();
    let router = router(&server);
    let token = access_token(&router, None).await;

    let answer = send(
        &router,
        "POST",
        "/revoke",
        format!("client_id=public&token={token}"),
    )
    .await;

    assert_eq!(answer.status, StatusCode::OK);
    assert!(server.verify_token(&token).await.is_err());
}

/// `Basic` credentials for `user` and `password`.
fn basic(user: &str, password: &str) -> String {
    let credentials = format!("{user}:{password}");
    format!(
        "Basic {}",
        base64::engine::general_purpose::STANDARD.encode(credentials)
    )
}

#[rstest]
#[case::public_without_a_secret("client_id=public&token=nope", None, StatusCode::OK)]
#[case::basic_with_its_header(
    "client_id=basic&token=nope",
    Some(basic("basic", "b4sic")),
    StatusCode::OK
)]
#[case::basic_without_its_header("client_id=basic&token=nope", None, StatusCode::UNAUTHORIZED)]
#[case::post_without_a_secret("client_id=confidential&token=nope", None, StatusCode::UNAUTHORIZED)]
#[case::post_with_its_secret(
    "client_id=confidential&client_secret=s3cret&token=nope",
    None,
    StatusCode::OK
)]
#[tokio::test]
async fn revocation_needs_a_secret_only_from_a_confidential_client(
    #[case] body: &str,
    #[case] authorization: Option<String>,
    #[case] status: StatusCode,
) {
    let server = builder().await.revocation(true).build().unwrap();

    let answer = send_with(
        &router(&server),
        "POST",
        "/revoke",
        body.to_owned(),
        authorization.as_deref(),
    )
    .await;

    assert_eq!(answer.status, status);
}

/// The SHA-256 hash of `s3cret` in lowercase hex, as Python's
/// `hashlib.sha256(b"s3cret").hexdigest()` and Go's store backend write it.
const S3CRET_SHA256: &str = "1ec1c26b50d5d3c58d9583181af8076655fe00756bf7285940ba3670f99fcba0";

#[tokio::test]
async fn the_provider_keeps_a_hash_of_the_secret_not_the_secret() {
    let provider = provider().await;

    let stored = provider.get_client("confidential").await.unwrap().unwrap();

    assert_eq!(
        (stored.client_secret, stored.client_secret_sha256),
        (None, Some(S3CRET_SHA256.to_owned()))
    );
}

/// The secret `confidential` presents in its revocation request for
/// `case`: the secret, another, or the SHA-256 hash the provider keeps.
fn presented(case: &str) -> String {
    match case {
        "hash" => S3CRET_SHA256.to_owned(),
        other => other.to_owned(),
    }
}

#[rstest]
#[case::the_secret("s3cret", StatusCode::OK)]
#[case::another_secret("wrong", StatusCode::UNAUTHORIZED)]
#[case::the_stored_hash("hash", StatusCode::UNAUTHORIZED)]
#[tokio::test]
async fn a_hashed_secret_authenticates_only_the_secret(
    #[case] case: &str,
    #[case] status: StatusCode,
) {
    let server = builder().await.revocation(true).build().unwrap();
    let secret = presented(case);
    let body = format!("client_id=confidential&client_secret={secret}&token=nope");

    let answer = send(&router(&server), "POST", "/revoke", body).await;

    assert_eq!(answer.status, status);
}

fn registering() -> ClientRegistrationOptions {
    ClientRegistrationOptions::new()
}

#[tokio::test]
async fn registration_refuses_a_redirect_uri_over_2048_characters() {
    let server = builder()
        .await
        .client_registration(registering())
        .build()
        .unwrap();
    let uri = format!("https://app.example.com/{}", "a".repeat(2048));
    let body = serde_json::json!({"redirect_uris": [uri]});

    let answer = send(&router(&server), "POST", "/register", body.to_string()).await;

    let refusal: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
    let description = refusal["error_description"].as_str().unwrap_or_default();
    assert_eq!(
        (
            answer.status,
            description.contains("URL should have at most 2048 characters")
        ),
        (StatusCode::BAD_REQUEST, true)
    );
}

#[rstest]
#[case::javascript("javascript:alert(1)", "native")]
#[case::data("data:text/html,hi", "native")]
#[case::file("file:///etc/passwd", "native")]
#[case::vbscript("vbscript:msgbox(1)", "native")]
#[case::native_http_on_another_host("http://app.example.com/cb", "native")]
#[case::web_on_loopback("https://localhost/cb", "web")]
#[case::web_over_http("http://app.example.com/cb", "web")]
#[tokio::test]
async fn registration_refuses_a_redirect_uri_its_application_type_may_not_use(
    #[case] uri: &str,
    #[case] application_type: &str,
) {
    let server = builder()
        .await
        .client_registration(registering())
        .build()
        .unwrap();
    let body = serde_json::json!({
        "redirect_uris": ["https://app.example.com/cb", uri],
        "application_type": application_type,
    });

    let answer = send(&router(&server), "POST", "/register", body.to_string()).await;

    let refusal: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
    assert_eq!(
        (answer.status, refusal["error"].as_str()),
        (StatusCode::BAD_REQUEST, Some("invalid_redirect_uri"))
    );
}

#[rstest]
#[case::native_loopback("http://127.0.0.1:3000/callback", "native")]
#[case::native_custom_scheme("myapp://callback", "native")]
#[case::web_https("https://app.example.com/cb", "web")]
#[tokio::test]
async fn registration_accepts_a_redirect_uri_its_application_type_may_use(
    #[case] uri: &str,
    #[case] application_type: &str,
) {
    let server = builder()
        .await
        .client_registration(registering())
        .build()
        .unwrap();
    let body = serde_json::json!({ "redirect_uris": [uri], "application_type": application_type });

    let answer = send(&router(&server), "POST", "/register", body.to_string()).await;

    assert_eq!(answer.status, StatusCode::CREATED);
}

#[tokio::test]
async fn registration_stores_no_key_set() {
    let server = builder()
        .await
        .client_registration(registering())
        .build()
        .unwrap();
    let body = serde_json::json!({
        "redirect_uris": [REDIRECT],
        "jwks": {"keys": [{"kty": "oct", "k": "AAAA"}]},
        "jwks_uri": "https://client.example.com/jwks.json",
    });

    let answer = send(&router(&server), "POST", "/register", body.to_string()).await;

    let client: serde_json::Value = serde_json::from_str(&answer.body).unwrap();
    let stored = server
        .provider()
        .get_client(client["client_id"].as_str().unwrap());
    let stored = stored.await.unwrap().unwrap();
    assert_eq!(
        (
            &client.get("jwks"),
            &client.get("jwks_uri"),
            &stored.jwks,
            &stored.jwks_uri
        ),
        (&None, &None, &None, &None)
    );
}

#[rstest]
#[case::at_the_limit(64 * 1024, StatusCode::BAD_REQUEST)]
#[case::over_the_limit(64 * 1024 + 1, StatusCode::PAYLOAD_TOO_LARGE)]
#[tokio::test]
async fn registration_reads_at_most_64_kib(#[case] size: usize, #[case] status: StatusCode) {
    let server = builder()
        .await
        .client_registration(registering())
        .build()
        .unwrap();
    // Valid JSON padded with spaces to `size` bytes, which registration
    // reads and refuses for its missing redirect URIs.
    let body = format!("{{}}{}", " ".repeat(size - 2));

    let answer = send(&router(&server), "POST", "/register", body).await;

    assert_eq!(answer.status, status);
}
