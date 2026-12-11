//! The token endpoint: PKCE, codes bound to their client and redirect URI,
//! refresh rotation, and the identity assertion grant.

use axum::http::StatusCode;
use rstest::rstest;

use fastmcp_oauth::{AuthorizationServer, JWT_BEARER_GRANT_TYPE};

use crate::support::{
    Behavior, Fixture, REDIRECT, VERIFIER, builder, code, confidential_client, direct_code,
    direct_tokens, exchange, post, public_client, register, routes_of, send, server, tokens,
};

/// A router over a fixture with one public client, `c`.
async fn setup(behavior: Behavior) -> axum::Router {
    let server = server(behavior);
    register(&server, vec![public_client("c"), public_client("other")]).await;
    routes_of(&server)
}

#[tokio::test]
async fn a_code_is_exchanged_for_tokens() {
    let router = setup(Behavior::Normal).await;
    let code = code(&router, "c", "&scope=read").await;
    let answer = send(
        &router,
        post("/token", &exchange("c", &code, VERIFIER), &[]),
    )
    .await;
    assert_eq!(answer.status, StatusCode::OK);
    assert_eq!(answer.header("cache-control"), "no-store");
    assert_eq!(answer.header("pragma"), "no-cache");
    let body = answer.json();
    assert_eq!(body["token_type"], "Bearer");
    assert_eq!(body["scope"], "read");
    assert_eq!(body["expires_in"], 3600);
}

#[rstest]
#[case::wrong_verifier(
    "&code_verifier=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
    401,
    "invalid_grant",
    "incorrect code_verifier"
)]
#[case::verifier_is_the_challenge(
    "&code_verifier=W8aP2d9ojJ3MXMBl8-jBTPyQS_dR4-RvA9dTaUm9pVw",
    401,
    "invalid_grant",
    "incorrect code_verifier"
)]
#[case::missing_verifier(
    "",
    400,
    "invalid_request",
    "authorization_code.code_verifier: Field required"
)]
#[tokio::test]
async fn pkce_protects_the_code(
    #[case] verifier: &str,
    #[case] status: u16,
    #[case] error: &str,
    #[case] description: &str,
) {
    let router = setup(Behavior::Normal).await;
    let code = code(&router, "c", "").await;
    let redirect = url::form_urlencoded::byte_serialize(REDIRECT.as_bytes()).collect::<String>();
    let form = format!(
        "grant_type=authorization_code&client_id=c&code={code}&redirect_uri={redirect}{verifier}"
    );
    let answer = send(&router, post("/token", &form, &[])).await;
    assert_eq!(answer.status.as_u16(), status);
    assert_eq!(answer.error(), (error.to_owned(), description.to_owned()));
}

#[tokio::test]
async fn a_code_works_once() {
    let router = setup(Behavior::Normal).await;
    let code = code(&router, "c", "").await;
    let form = exchange("c", &code, VERIFIER);
    let first = send(&router, post("/token", &form, &[])).await;
    let replay = send(&router, post("/token", &form, &[])).await;
    assert_eq!(first.status, StatusCode::OK);
    assert_eq!(replay.status, StatusCode::UNAUTHORIZED);
    let expected = (
        "invalid_grant".to_owned(),
        "authorization code does not exist".to_owned(),
    );
    assert_eq!(replay.error(), expected);
}

#[tokio::test]
async fn a_code_is_not_redeemed_by_another_client() {
    let router = setup(Behavior::Normal).await;
    let code = code(&router, "c", "").await;
    let answer = send(
        &router,
        post("/token", &exchange("other", &code, VERIFIER), &[]),
    )
    .await;
    let expected = (
        "invalid_grant".to_owned(),
        "authorization code does not exist".to_owned(),
    );
    assert_eq!(answer.status, StatusCode::UNAUTHORIZED);
    assert_eq!(answer.error(), expected);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn concurrent_redemptions_of_one_code_issue_tokens_once() {
    let router = setup(Behavior::Normal).await;
    let code = code(&router, "c", "").await;
    let form = exchange("c", &code, VERIFIER);
    let attempts = (0..16).map(|_| {
        let router = router.clone();
        let form = form.clone();
        tokio::spawn(async move { send(&router, post("/token", &form, &[])).await.status })
    });
    let mut statuses = Vec::new();
    for attempt in attempts.collect::<Vec<_>>() {
        statuses.push(attempt.await.unwrap());
    }
    let issued = statuses.iter().filter(|s| **s == StatusCode::OK).count();
    assert_eq!(issued, 1, "{statuses:?}");
}

#[rstest]
#[case::mismatched("&scope=read", "&redirect_uri=http%3A%2F%2Flocalhost%3A3000%2Fother")]
#[case::omitted_when_given("&scope=read", "")]
#[tokio::test]
async fn a_code_is_bound_to_its_redirect_uri(#[case] extra: &str, #[case] redirect: &str) {
    let router = setup(Behavior::Normal).await;
    let code = code(&router, "c", extra).await;
    let form = format!(
        "grant_type=authorization_code&client_id=c&code={code}&code_verifier={VERIFIER}{redirect}"
    );
    let answer = send(&router, post("/token", &form, &[])).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    let message = "redirect_uri did not match the one used when creating auth code";
    assert_eq!(
        answer.error(),
        ("invalid_request".to_owned(), message.to_owned())
    );
}

/// A code from an authorization request that left out the redirect URI.
async fn code_without_redirect(router: &axum::Router) -> String {
    let query = crate::support::authorize_query("c", "");
    let query = query.replace("&redirect_uri=http%3A%2F%2Flocalhost%3A3000%2Fcallback", "");
    let answer = send(router, crate::support::get(&query)).await;
    answer.location_param("code").unwrap()
}

#[rstest]
#[case::given_when_omitted(
    "&redirect_uri=http%3A%2F%2Flocalhost%3A3000%2Fcallback",
    StatusCode::BAD_REQUEST
)]
#[case::omitted_again("", StatusCode::OK)]
#[tokio::test]
async fn a_code_issued_without_a_redirect_uri_must_be_redeemed_without_one(
    #[case] redirect: &str,
    #[case] status: StatusCode,
) {
    let router = setup(Behavior::Normal).await;
    let code = code_without_redirect(&router).await;
    let form = format!(
        "grant_type=authorization_code&client_id=c&code={code}&code_verifier={VERIFIER}{redirect}"
    );
    let answer = send(&router, post("/token", &form, &[])).await;
    assert_eq!(answer.status, status);
}

#[tokio::test]
async fn an_expired_code_is_refused() {
    let router = setup(Behavior::ExpiredCode).await;
    let code = code(&router, "c", "").await;
    let answer = send(
        &router,
        post("/token", &exchange("c", &code, VERIFIER), &[]),
    )
    .await;
    let expected = (
        "invalid_grant".to_owned(),
        "authorization code has expired".to_owned(),
    );
    assert_eq!(answer.status, StatusCode::UNAUTHORIZED);
    assert_eq!(answer.error(), expected);
}

fn refresh_form(client_id: &str, token: &str, scope: &str) -> String {
    format!("grant_type=refresh_token&client_id={client_id}&refresh_token={token}{scope}")
}

#[tokio::test]
async fn a_refresh_rotates_the_tokens() {
    let router = setup(Behavior::Normal).await;
    let issued = tokens(&router, "c").await;
    let refresh = issued["refresh_token"].as_str().unwrap();
    let form = refresh_form("c", refresh, "&scope=read");
    let rotated = send(&router, post("/token", &form, &[])).await;
    let replay = send(&router, post("/token", &form, &[])).await;
    assert_eq!(rotated.status, StatusCode::OK);
    assert_eq!(rotated.json()["scope"], "read");
    assert_ne!(rotated.json()["refresh_token"], issued["refresh_token"]);
    let expected = (
        "invalid_grant".to_owned(),
        "refresh token does not exist".to_owned(),
    );
    assert_eq!(replay.error(), expected);
}

#[tokio::test]
async fn a_refresh_keeps_the_scopes_when_it_names_none() {
    let router = setup(Behavior::Normal).await;
    let issued = tokens(&router, "c").await;
    let form = refresh_form("c", issued["refresh_token"].as_str().unwrap(), "");
    let rotated = send(&router, post("/token", &form, &[])).await;
    assert_eq!(rotated.json()["scope"], "read write");
}

#[tokio::test]
async fn a_refresh_cannot_widen_the_scopes() {
    let router = setup(Behavior::Normal).await;
    let code = code(&router, "c", "&scope=read").await;
    let issued = send(
        &router,
        post("/token", &exchange("c", &code, VERIFIER), &[]),
    )
    .await;
    let refresh = issued.json()["refresh_token"].as_str().unwrap().to_owned();
    let form = refresh_form("c", &refresh, "&scope=read+write");
    let answer = send(&router, post("/token", &form, &[])).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    let message = "cannot request scope `write` not provided by refresh token";
    assert_eq!(
        answer.error(),
        ("invalid_scope".to_owned(), message.to_owned())
    );
}

#[tokio::test]
async fn a_refresh_token_of_another_client_does_not_exist() {
    let router = setup(Behavior::Normal).await;
    let issued = tokens(&router, "c").await;
    let form = refresh_form("other", issued["refresh_token"].as_str().unwrap(), "");
    let answer = send(&router, post("/token", &form, &[])).await;
    let expected = (
        "invalid_grant".to_owned(),
        "refresh token does not exist".to_owned(),
    );
    assert_eq!(answer.status, StatusCode::UNAUTHORIZED);
    assert_eq!(answer.error(), expected);
}

#[tokio::test]
async fn an_expired_refresh_token_is_refused() {
    let router = setup(Behavior::ExpiredRefresh).await;
    let issued = tokens(&router, "c").await;
    let form = refresh_form("c", issued["refresh_token"].as_str().unwrap(), "");
    let answer = send(&router, post("/token", &form, &[])).await;
    let expected = (
        "invalid_grant".to_owned(),
        "refresh token has expired".to_owned(),
    );
    assert_eq!(answer.status, StatusCode::UNAUTHORIZED);
    assert_eq!(answer.error(), expected);
}

#[rstest]
#[case::code(
    |code: &str, _: &str| exchange("c", code, VERIFIER),
    StatusCode::BAD_REQUEST,
    ("invalid_target", "unknown resource")
)]
#[case::refresh(
    |_: &str, refresh: &str| format!("grant_type=refresh_token&client_id=c&refresh_token={refresh}"),
    StatusCode::UNAUTHORIZED,
    ("invalid_grant", "rotated already")
)]
#[tokio::test]
async fn a_provider_refusal_reaches_the_client(
    #[case] form: fn(&str, &str) -> String,
    #[case] status: StatusCode,
    #[case] error: (&str, &str),
) {
    let server = server(Behavior::Refuse);
    register(&server, vec![public_client("c")]).await;
    let code = direct_code(&server, "c").await;
    let refresh = direct_tokens(&server, "c").await.refresh_token.unwrap();
    let answer = send(
        &routes_of(&server),
        post("/token", &form(&code, &refresh), &[]),
    )
    .await;
    assert_eq!(answer.status, status);
    assert_eq!(answer.error(), (error.0.to_owned(), error.1.to_owned()));
}

/// A server with the identity assertion grant as `enabled`, over a fixture
/// with `behavior`, with a public client `pub` and a confidential client
/// `conf` that may use the grant.
async fn assertion_server(
    enabled: bool,
    behavior: Behavior,
) -> (AuthorizationServer<Fixture>, axum::Router) {
    let server = builder(Fixture::new(behavior))
        .identity_assertion(enabled)
        .build()
        .unwrap();
    let grant = JWT_BEARER_GRANT_TYPE.to_owned();
    let mut public = public_client("pub");
    public.grant_types.push(grant.clone());
    let mut confidential = confidential_client("conf", "client_secret_post", "s3cret");
    confidential.grant_types.push(grant);
    register(&server, vec![public, confidential]).await;
    let router = routes_of(&server);
    (server, router)
}

const ASSERTION: &str = "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer&assertion=jag&scope=read+write";

#[rstest]
#[case::disabled(
    false,
    Behavior::Normal,
    "&client_id=conf&client_secret=s3cret",
    400,
    "unsupported_grant_type",
    "The JWT bearer grant is not supported by this authorization server"
)]
#[case::public_client(
    true,
    Behavior::Normal,
    "&client_id=pub",
    400,
    "unauthorized_client",
    "The JWT bearer grant requires a confidential client"
)]
#[case::default_refusal(
    true,
    Behavior::Normal,
    "&client_id=conf&client_secret=s3cret",
    400,
    "unsupported_grant_type",
    "The JWT bearer grant is not supported by this authorization server"
)]
#[case::another_resource(
    true,
    Behavior::Assertion,
    "&client_id=conf&client_secret=s3cret&resource=https%3A%2F%2Felsewhere.example.com%2Fmcp",
    400,
    "invalid_target",
    "The requested resource is not this server's MCP endpoint"
)]
#[tokio::test]
async fn the_identity_assertion_grant_is_refused(
    #[case] enabled: bool,
    #[case] behavior: Behavior,
    #[case] credentials: &str,
    #[case] status: u16,
    #[case] error: &str,
    #[case] description: &str,
) {
    let (_, router) = assertion_server(enabled, behavior).await;
    let answer = send(
        &router,
        post("/token", &format!("{ASSERTION}{credentials}"), &[]),
    )
    .await;
    assert_eq!(answer.status.as_u16(), status);
    assert_eq!(answer.error(), (error.to_owned(), description.to_owned()));
}

#[tokio::test]
async fn a_provider_that_takes_identity_assertions_issues_tokens() {
    let (server, router) = assertion_server(true, Behavior::Assertion).await;
    let form = format!("{ASSERTION}&client_id=conf&client_secret=s3cret");
    let answer = send(&router, post("/token", &form, &[])).await;
    assert_eq!(answer.status, StatusCode::OK);
    assert_eq!(answer.json()["access_token"], "for-jag");
    assert_eq!(answer.json()["scope"], "read write");
    let printed = server.provider().printed_assertion.lock().unwrap().clone();
    assert!(
        printed.contains("<redacted>") && !printed.contains("jag"),
        "{printed}"
    );
}

#[rstest]
#[case::no_grant_type(
    "client_id=c",
    ": Unable to extract tag using discriminator 'grant_type'"
)]
#[case::unknown_grant_type(
    "client_id=c&grant_type=password",
    ": Input tag 'password' found using 'grant_type' does not match any of the expected tags: 'authorization_code', 'refresh_token', 'urn:ietf:params:oauth:grant-type:jwt-bearer'"
)]
#[case::code_without_fields(
    "client_id=c&grant_type=authorization_code",
    "authorization_code.code: Field required\nauthorization_code.code_verifier: Field required"
)]
#[case::refresh_without_token(
    "client_id=c&grant_type=refresh_token",
    "refresh_token.refresh_token: Field required"
)]
#[case::assertion_without_assertion(
    "client_id=c&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer",
    "urn:ietf:params:oauth:grant-type:jwt-bearer.assertion: Field required"
)]
#[tokio::test]
async fn a_malformed_token_request_is_invalid(#[case] form: &str, #[case] description: &str) {
    let router = setup(Behavior::Normal).await;
    let answer = send(&router, post("/token", form, &[])).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(
        answer.error(),
        ("invalid_request".to_owned(), description.to_owned())
    );
}

#[tokio::test]
async fn a_grant_type_the_client_did_not_register_is_unsupported() {
    let router = setup(Behavior::Normal).await;
    let answer = send(
        &router,
        post("/token", &format!("{ASSERTION}&client_id=c"), &[]),
    )
    .await;
    let message = "Unsupported grant type (supported grant types are ['authorization_code', 'refresh_token'])";
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(
        answer.error(),
        ("unsupported_grant_type".to_owned(), message.to_owned())
    );
}

/// A provider behind an `Arc` serves the whole flow, so an application can
/// keep a handle on the provider its server uses.
#[tokio::test]
async fn a_shared_provider_issues_and_rotates_tokens() {
    let provider = std::sync::Arc::new(fastmcp_oauth::InMemoryOAuthProvider::new());
    let server = builder(provider.clone()).build().unwrap();
    fastmcp_oauth::OAuthProvider::register_client(&*provider, public_client("c"))
        .await
        .unwrap();
    let router = routes_of(&server);
    let issued = tokens(&router, "c").await;
    let form = refresh_form("c", issued["refresh_token"].as_str().unwrap(), "");
    let rotated = send(&router, post("/token", &form, &[])).await;
    assert_eq!(rotated.status, StatusCode::OK);
    assert_eq!(rotated.json()["scope"], "read write");
}
