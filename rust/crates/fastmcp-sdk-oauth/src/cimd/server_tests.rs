//! Clients from client ID metadata documents, through the authorization
//! server's endpoints: discovery, authorization against the document's
//! redirect URIs, `private_key_jwt` at the token endpoint with the client
//! named or inferred from the assertion, replay, the scopes a document may
//! claim, and the grants it may not.

use std::{
    sync::Arc,
    time::{SystemTime, UNIX_EPOCH},
};

use axum::{
    Router,
    body::Body,
    http::{Request, StatusCode},
};
use base64::Engine as _;
use fastmcp::auth::AuthProvider as _;
use fastmcp_auth::testing::RsaKeyPair;
use http_body_util::BodyExt as _;
use rstest::rstest;
use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};
use tower::ServiceExt as _;

use super::{
    CimdClientManager, CimdClientManagerBuilder,
    testing::{FakeTransport, Reply},
};
use crate::{
    AuthorizationServer, ClientInfo, ClientRegistrationOptions, InMemoryOAuthProvider,
    JWT_BEARER_GRANT_TYPE, OAuthProvider as _,
};

const BASE: &str = "http://localhost:8000";
const TOKEN_ENDPOINT: &str = "http://localhost:8000/token";
const URL: &str = "https://client.example.com/oauth/metadata.json";
/// A client ID metadata document URL whose document authenticates with
/// `none`.
const PUBLIC_URL: &str = "https://client.example.com/oauth/public.json";
const REDIRECT: &str = "http://localhost:3000/callback";
const VERIFIER: &str = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const ASSERTION_TYPE: &str = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer";

/// The key the document at [`URL`] publishes inline.
fn key() -> &'static RsaKeyPair {
    static KEY: std::sync::OnceLock<RsaKeyPair> = std::sync::OnceLock::new();
    KEY.get_or_init(|| RsaKeyPair::generate("client-key"))
}

/// A transport that serves a `private_key_jwt` document with `scope` at
/// [`URL`] and a `none` document at [`PUBLIC_URL`], both listing the JWT
/// bearer grant.
fn transport(scope: &str) -> Arc<FakeTransport> {
    let grants = ["authorization_code", "refresh_token", JWT_BEARER_GRANT_TYPE];
    let transport = Arc::new(FakeTransport::default());
    let document = json!({
        "client_id": URL,
        "redirect_uris": [REDIRECT],
        "token_endpoint_auth_method": "private_key_jwt",
        "jwks": {"keys": [key().jwk()]},
        "grant_types": grants,
        "scope": scope,
    });
    transport.serve(URL, Reply::json(&document, &[]));
    let public = json!({
        "client_id": PUBLIC_URL,
        "redirect_uris": [REDIRECT],
        "token_endpoint_auth_method": "none",
        "grant_types": grants,
    });
    transport.serve(PUBLIC_URL, Reply::json(&public, &[]));
    transport
}

fn manager(
    configure: impl FnOnce(CimdClientManagerBuilder) -> CimdClientManagerBuilder,
) -> CimdClientManager {
    configure(CimdClientManager::builder().transport(transport("read"))).build()
}

/// A server over an in-memory provider that knows `registered`, a public
/// client with a UUID-like ID, and resolves documents with `manager`.  It
/// requires `read`, which is then the one scope a document client may get.
async fn server(manager: Option<CimdClientManager>) -> AuthorizationServer<InMemoryOAuthProvider> {
    let provider = InMemoryOAuthProvider::new();
    let mut client = ClientInfo::new("registered");
    client.redirect_uris = Some(vec![REDIRECT.to_owned()]);
    client.token_endpoint_auth_method = Some("none".to_owned());
    provider.register_client(client).await.unwrap();
    let mut builder = AuthorizationServer::builder(provider, BASE)
        .identity_assertion(true)
        .required_scopes(["read"]);
    if let Some(manager) = manager {
        builder = builder.cimd(manager);
    }
    builder.build().unwrap()
}

fn router(server: &AuthorizationServer<InMemoryOAuthProvider>) -> Router {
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
    body: Value,
}

async fn send(router: &Router, method: &str, target: &str, form: &[(&str, &str)]) -> Answer {
    let body = url::form_urlencoded::Serializer::new(String::new())
        .extend_pairs(form)
        .finish();
    let request = Request::builder()
        .method(method)
        .uri(target)
        .header("content-type", "application/x-www-form-urlencoded")
        .body(Body::from(body))
        .unwrap();
    let response = router.clone().oneshot(request).await.unwrap();
    let status = response.status();
    let location = response.headers().get("location");
    let location = location.map_or("", |l| l.to_str().unwrap()).to_owned();
    let body = response.into_body().collect().await.unwrap().to_bytes();
    Answer {
        status,
        location,
        body: serde_json::from_slice(&body).unwrap_or(Value::Null),
    }
}

/// The `/authorize` answer for `client_id` asking for `scope` and
/// redirecting to `redirect_uri`.
async fn authorize(router: &Router, client_id: &str, scope: &str, redirect_uri: &str) -> Answer {
    let challenge =
        base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(Sha256::digest(VERIFIER));
    let query = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("response_type", "code")
        .append_pair("client_id", client_id)
        .append_pair("redirect_uri", redirect_uri)
        .append_pair("code_challenge", &challenge)
        .append_pair("code_challenge_method", "S256")
        .append_pair("scope", scope)
        .append_pair("state", "st")
        .finish();
    send(router, "GET", &format!("/authorize?{query}"), &[]).await
}

/// The value of `name` in the query of `location`, or `""`.
fn query_value(location: &str, name: &str) -> String {
    let location = url::Url::parse(location).unwrap();
    let value = location.query_pairs().find(|(k, _)| k == name);
    value.map_or_else(String::new, |(_, v)| v.into_owned())
}

/// A code for the document client [`URL`].
async fn code(router: &Router) -> String {
    let answer = authorize(router, URL, "read", REDIRECT).await;
    query_value(&answer.location, "code")
}

fn now() -> f64 {
    let since = SystemTime::now().duration_since(UNIX_EPOCH).unwrap();
    since.as_secs_f64().floor()
}

/// An assertion for [`URL`] at the token endpoint, signed by its key.
fn assertion(jti: &str) -> String {
    let now = now();
    let claims = json!({"iss": URL, "sub": URL, "aud": TOKEN_ENDPOINT, "iat": now, "exp": now + 60.0, "jti": jti});
    key().token(&claims)
}

/// The token request form for `code` with `client`'s credentials.
fn exchange<'a>(code: &'a str, client: &[(&'a str, &'a str)]) -> Vec<(&'a str, &'a str)> {
    let mut form = vec![
        ("grant_type", "authorization_code"),
        ("code", code),
        ("redirect_uri", REDIRECT),
        ("code_verifier", VERIFIER),
    ];
    form.extend_from_slice(client);
    form
}

/// An unsigned token with `header` and `claims`, for the checks that read
/// an assertion before its signature.
fn unsigned(header: &Value, claims: &Value) -> String {
    let encode =
        |value: &Value| base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(value.to_string());
    format!("{}.{}.c2ln", encode(header), encode(claims))
}

async fn metadata(server: &AuthorizationServer<InMemoryOAuthProvider>) -> Value {
    let answer = send(
        &router(server),
        "GET",
        "/.well-known/oauth-authorization-server",
        &[],
    )
    .await;
    answer.body
}

#[rstest]
#[case::without_cimd(None, Value::Null, json!(["client_secret_post", "client_secret_basic"]))]
#[case::with_cimd(Some(true), json!(true), json!(["client_secret_post", "client_secret_basic", "private_key_jwt"]))]
#[case::with_a_disabled_manager(Some(false), Value::Null, json!(["client_secret_post", "client_secret_basic"]))]
#[tokio::test]
async fn the_metadata_advertises_documents_and_private_key_jwt_with_an_enabled_manager(
    #[case] enabled: Option<bool>,
    #[case] supported: Value,
    #[case] methods: Value,
) {
    let server = server(enabled.map(|enabled| manager(|b| b.enabled(enabled)))).await;

    let metadata = metadata(&server).await;

    assert_eq!(
        (
            &metadata["client_id_metadata_document_supported"],
            &metadata["token_endpoint_auth_methods_supported"],
        ),
        (&supported, &methods)
    );
}

#[tokio::test]
async fn an_advertised_private_key_jwt_method_is_not_repeated() {
    let server = AuthorizationServer::builder(InMemoryOAuthProvider::new(), BASE)
        .token_endpoint_auth_methods(["private_key_jwt"])
        .cimd(manager(|b| b))
        .build()
        .unwrap();

    let metadata = metadata(&server).await;

    assert_eq!(
        metadata["token_endpoint_auth_methods_supported"],
        json!(["private_key_jwt"])
    );
}

#[rstest]
#[case::enabled(true, StatusCode::FOUND, true)]
#[case::disabled(false, StatusCode::BAD_REQUEST, false)]
#[tokio::test]
async fn a_document_client_authorizes_only_with_an_enabled_manager(
    #[case] enabled: bool,
    #[case] status: StatusCode,
    #[case] issued: bool,
) {
    let server = server(Some(manager(|b| b.enabled(enabled)))).await;

    let answer = authorize(&router(&server), URL, "read", REDIRECT).await;

    assert_eq!(
        (answer.status, answer.location.contains("code=")),
        (status, issued)
    );
}

#[tokio::test]
async fn a_registered_client_is_still_found_with_a_manager() {
    let server = server(Some(manager(|b| b))).await;

    let answer = authorize(&router(&server), "registered", "", REDIRECT).await;

    assert_eq!(answer.status, StatusCode::FOUND);
}

#[tokio::test]
async fn a_redirect_uri_the_document_does_not_list_is_refused() {
    let server = server(Some(manager(|b| b))).await;

    let answer = authorize(
        &router(&server),
        URL,
        "read",
        "http://localhost:3000/elsewhere",
    )
    .await;

    assert_eq!(
        (answer.status, &answer.body["error"]),
        (StatusCode::BAD_REQUEST, &json!("invalid_request"))
    );
}

/// The scopes the server allows, by where they are set: the manager's own,
/// the registration's valid scopes, and the server's required scopes.
struct Allowed {
    manager: Option<&'static [&'static str]>,
    registration: Option<&'static [&'static str]>,
    required: &'static [&'static str],
}

#[rstest]
#[case::registration_narrows_an_unrestricted_manager(
    Allowed { manager: None, registration: Some(&["read"]), required: &[] },
    "admin",
    "invalid_scope"
)]
#[case::registration_allows(
    Allowed { manager: None, registration: Some(&["read"]), required: &[] },
    "read",
    ""
)]
#[case::the_managers_own_scopes_win(
    Allowed { manager: Some(&["admin"]), registration: Some(&["read"]), required: &[] },
    "admin",
    ""
)]
#[case::registration_wins_over_required(
    Allowed { manager: None, registration: Some(&["read", "admin"]), required: &["read"] },
    "admin",
    ""
)]
#[case::required_narrows_without_registration(
    Allowed { manager: None, registration: None, required: &["read"] },
    "admin",
    "invalid_scope"
)]
#[case::required_allows_without_registration(
    Allowed { manager: None, registration: None, required: &["read"] },
    "read",
    ""
)]
#[case::nothing_set_allows_no_scope(
    Allowed { manager: None, registration: None, required: &[] },
    "read",
    "invalid_scope"
)]
#[tokio::test]
async fn a_document_claims_only_the_scopes_the_server_allows(
    #[case] allowed: Allowed,
    #[case] requested: &str,
    #[case] error: &str,
) {
    // The document claims "read admin".
    let mut manager = CimdClientManager::builder().transport(transport("read admin"));
    if let Some(scopes) = allowed.manager {
        manager = manager.valid_scopes(scopes.iter().copied());
    }
    let mut builder = AuthorizationServer::builder(InMemoryOAuthProvider::new(), BASE)
        .required_scopes(allowed.required.iter().copied())
        .cimd(manager.build());
    if let Some(scopes) = allowed.registration {
        builder = builder.client_registration(
            ClientRegistrationOptions::new().valid_scopes(scopes.iter().copied()),
        );
    }
    let server = builder.build().unwrap();

    let answer = authorize(&router(&server), URL, requested, REDIRECT).await;

    assert_eq!(query_value(&answer.location, "error"), error);
}

#[rstest]
#[case::named(&[("client_id", URL)])]
#[case::inferred_from_the_assertion(&[])]
#[tokio::test]
async fn a_document_client_exchanges_its_code_with_a_signed_assertion(
    #[case] client_id: &[(&str, &str)],
) {
    let server = server(Some(manager(|b| b))).await;
    let router = router(&server);
    let code = code(&router).await;
    let assertion = assertion("one");
    let mut client = client_id.to_vec();
    client.extend([
        ("client_assertion_type", ASSERTION_TYPE),
        ("client_assertion", &assertion),
    ]);

    let answer = send(&router, "POST", "/token", &exchange(&code, &client)).await;

    assert_eq!(
        (answer.status, &answer.body["token_type"]),
        (StatusCode::OK, &json!("Bearer"))
    );
}

#[tokio::test]
async fn a_replayed_assertion_is_refused() {
    let server = server(Some(manager(|b| b))).await;
    let router = router(&server);
    let assertion = assertion("once");
    let client = [
        ("client_assertion_type", ASSERTION_TYPE),
        ("client_assertion", assertion.as_str()),
    ];
    let first = code(&router).await;
    send(&router, "POST", "/token", &exchange(&first, &client)).await;
    let second = code(&router).await;

    let answer = send(&router, "POST", "/token", &exchange(&second, &client)).await;

    let description = answer.body["error_description"].as_str().unwrap();
    assert_eq!(
        (
            answer.status,
            &answer.body["error"],
            description.starts_with("Invalid client assertion: ")
        ),
        (StatusCode::UNAUTHORIZED, &json!("invalid_client"), true)
    );
}

#[tokio::test]
async fn a_document_cannot_grant_its_client_the_jwt_bearer_grant() {
    let server = server(Some(manager(|b| b))).await;
    let assertion = assertion("bearer");
    let form = [
        ("grant_type", JWT_BEARER_GRANT_TYPE),
        ("assertion", "an-id-jag"),
        ("client_assertion_type", ASSERTION_TYPE),
        ("client_assertion", assertion.as_str()),
    ];

    let answer = send(&router(&server), "POST", "/token", &form).await;

    assert_eq!(
        (
            answer.status,
            &answer.body["error"],
            &answer.body["error_description"]
        ),
        (
            StatusCode::BAD_REQUEST,
            &json!("unsupported_grant_type"),
            &json!(
                "Unsupported grant type (supported grant types are ['authorization_code', 'refresh_token'])"
            )
        )
    );
}

/// An unsigned assertion whose `sub` is `sub`.
fn naming(sub: &Value) -> String {
    unsigned(&json!({"alg": "RS256"}), &json!({"sub": sub}))
}

#[rstest]
#[case::no_assertion(None, None, "Missing client_assertion")]
#[case::empty_assertion(None, Some(String::new()), "Missing client_assertion")]
#[case::not_a_jwt(None, Some("not-a-jwt".to_owned()), "Invalid client assertion")]
#[case::header_not_an_object(None, Some(unsigned(&json!([1]), &json!({"sub": URL}))), "Invalid client assertion")]
#[case::claims_not_json(None, Some("e30.bm90LWpzb24.c2ln".to_owned()), "Invalid client assertion")]
#[case::no_subject(None, Some(unsigned(&json!({}), &json!({}))), "Missing client assertion subject")]
#[case::empty_subject(None, Some(naming(&json!(""))), "Missing client assertion subject")]
#[case::subject_not_a_string(None, Some(naming(&json!(7))), "Missing client assertion subject")]
#[case::unknown_subject(None, Some(naming(&json!("nobody"))), "Invalid client_id")]
#[case::subject_without_private_key_jwt(None, Some(naming(&json!(PUBLIC_URL))), "Client does not use private_key_jwt")]
#[case::subject_registered_without_private_key_jwt(None, Some(naming(&json!("registered"))), "Client does not use private_key_jwt")]
#[case::named_without_an_assertion(Some(URL), None, "Missing client_assertion")]
#[case::named_with_an_empty_assertion(Some(URL), Some(String::new()), "Missing client_assertion")]
#[tokio::test]
async fn a_bad_client_assertion_is_refused(
    #[case] client_id: Option<&str>,
    #[case] assertion: Option<String>,
    #[case] description: &str,
) {
    let server = server(Some(manager(|b| b))).await;
    let mut form = vec![("grant_type", "authorization_code"), ("code", "x")];
    form.extend(client_id.map(|id| ("client_id", id)));
    form.push(("client_assertion_type", ASSERTION_TYPE));
    form.extend(assertion.as_deref().map(|a| ("client_assertion", a)));

    let answer = send(&router(&server), "POST", "/token", &form).await;

    assert_eq!(
        (answer.status, &answer.body["error_description"]),
        (StatusCode::UNAUTHORIZED, &json!(description))
    );
}

#[rstest]
#[case::missing(None)]
#[case::other(Some("urn:example:other"))]
#[tokio::test]
async fn a_private_key_jwt_client_must_send_the_jwt_bearer_assertion_type(
    #[case] assertion_type: Option<&str>,
) {
    let server = server(Some(manager(|b| b))).await;
    let assertion = assertion("typed");
    let mut form = vec![
        ("grant_type", "authorization_code"),
        ("code", "x"),
        ("client_id", URL),
    ];
    form.extend(assertion_type.map(|t| ("client_assertion_type", t)));
    form.push(("client_assertion", &assertion));

    let answer = send(&router(&server), "POST", "/token", &form).await;

    assert_eq!(
        answer.body["error_description"],
        json!(format!(
            "Invalid client_assertion_type: expected {ASSERTION_TYPE}"
        ))
    );
}

#[tokio::test]
async fn a_registered_client_authenticates_with_its_method_beside_a_manager() {
    let server = server(Some(manager(|b| b))).await;
    let form = [
        ("grant_type", "authorization_code"),
        ("code", "x"),
        ("client_id", "registered"),
    ];

    let answer = send(&router(&server), "POST", "/token", &form).await;

    assert_eq!(
        answer.body["error_description"],
        json!("authorization_code.code_verifier: Field required")
    );
}

#[tokio::test]
async fn an_assertion_without_a_manager_does_not_name_the_client() {
    let server = server(None).await;
    let assertion = assertion("no-manager");
    let form = [
        ("grant_type", "authorization_code"),
        ("code", "x"),
        ("client_assertion_type", ASSERTION_TYPE),
        ("client_assertion", assertion.as_str()),
    ];

    let answer = send(&router(&server), "POST", "/token", &form).await;

    assert_eq!(answer.body["error_description"], json!("Missing client_id"));
}

#[tokio::test]
async fn a_document_client_revokes_with_a_signed_assertion() {
    let manager = manager(|b| b);
    let server = AuthorizationServer::builder(InMemoryOAuthProvider::new(), BASE)
        .revocation(true)
        .required_scopes(["read"])
        .cimd(manager)
        .build()
        .unwrap();
    let router = router(&server);
    let code = code(&router).await;
    let first = assertion("issue");
    let client = [
        ("client_assertion_type", ASSERTION_TYPE),
        ("client_assertion", first.as_str()),
    ];
    let tokens = send(&router, "POST", "/token", &exchange(&code, &client)).await;
    let token = tokens.body["access_token"].as_str().unwrap().to_owned();
    let second = assertion("revoke");
    let form = [
        ("token", token.as_str()),
        ("client_assertion_type", ASSERTION_TYPE),
        ("client_assertion", second.as_str()),
    ];

    let answer = send(&router, "POST", "/revoke", &form).await;

    assert_eq!(
        (answer.status, server.verify_token(&token).await.is_err()),
        (StatusCode::OK, true)
    );
}

/// A server that resolves [`PUBLIC_URL`] to a document whose one redirect
/// URI is `pattern`.
async fn serving_pattern(pattern: &str) -> AuthorizationServer<InMemoryOAuthProvider> {
    let transport = Arc::new(FakeTransport::default());
    let document = json!({
        "client_id": PUBLIC_URL,
        "redirect_uris": [pattern],
        "token_endpoint_auth_method": "none",
    });
    transport.serve(PUBLIC_URL, Reply::json(&document, &[]));
    server(Some(
        CimdClientManager::builder().transport(transport).build(),
    ))
    .await
}

/// Matching a long redirect URI against a long pattern costs the product
/// of their lengths, so a URI over the limit is refused before it is
/// normalized or matched.
#[tokio::test]
async fn a_redirect_uri_over_the_length_limit_is_refused_before_matching() {
    let server = serving_pattern(&format!("https://evil.example/*{}b", "a".repeat(1900))).await;
    let uri = format!("https://evil.example/{}", "a".repeat(100_000));

    let form = [
        ("response_type", "code"),
        ("client_id", PUBLIC_URL),
        ("redirect_uri", uri.as_str()),
        ("code_challenge", "x"),
    ];

    let answer = send(&router(&server), "POST", "/authorize", &form).await;

    assert_eq!(
        (answer.status, answer.body["error_description"].as_str()),
        (
            StatusCode::BAD_REQUEST,
            Some("redirect_uri: URL should have at most 2048 characters")
        )
    );
}

/// Matching a redirect URI against a document's patterns is the costly
/// part of a refused request, so the error answer reuses the verdict.
#[tokio::test]
async fn a_refused_redirect_uri_is_matched_once() {
    let server = serving_pattern("https://evil.example/*b").await;
    let router = router(&server);
    let before = crate::redirect::glob_matches();

    let answer = authorize(&router, PUBLIC_URL, "", "https://evil.example/aaaa").await;

    assert_eq!(
        (answer.status, crate::redirect::glob_matches() - before),
        (StatusCode::BAD_REQUEST, 1)
    );
}

/// A server's own redirect patterns, such as an `OAuthProxy`'s, apply to
/// every document client, whatever the manager allows.
#[rstest]
#[case::no_patterns(None, StatusCode::FOUND)]
#[case::matching(Some("http://localhost:*"), StatusCode::FOUND)]
#[case::not_matching(Some("https://app.example.com/*"), StatusCode::BAD_REQUEST)]
#[tokio::test]
async fn a_servers_document_patterns_apply_to_document_clients(
    #[case] pattern: Option<&str>,
    #[case] expected: StatusCode,
) {
    let server = AuthorizationServer::builder(InMemoryOAuthProvider::new(), BASE)
        .required_scopes(["read"])
        .cimd(manager(|b| b))
        .document_patterns(pattern.map(|p| vec![p.to_owned()]))
        .build()
        .unwrap();

    let answer = authorize(&router(&server), PUBLIC_URL, "read", REDIRECT).await;

    assert_eq!(answer.status, expected);
}
