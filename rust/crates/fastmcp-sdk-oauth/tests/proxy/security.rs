//! The proxy's security defaults: what it refuses to build with, the
//! redirect URIs clients may use, and codes bound to the proxy that issued
//! them.

use axum::http::StatusCode;
use fastmcp_oauth::{Consent, OAuthProxyBuilder};
use rstest::rstest;

use crate::support::{BASE, Env, REDIRECT, VERIFIER, challenge, encode};

fn without_patterns(builder: OAuthProxyBuilder) -> OAuthProxyBuilder {
    builder.insecure_allow_any_client_redirect_uri(false)
}

#[rstest]
#[case::no_patterns(without_patterns, "needs allowed_client_redirect_uris")]
#[case::external_consent_without_patterns(|b: OAuthProxyBuilder| without_patterns(b.consent(Consent::External)), "needs allowed_client_redirect_uris")]
#[tokio::test]
async fn the_proxy_refuses_options_it_cannot_serve_safely(
    #[case] change: fn(OAuthProxyBuilder) -> OAuthProxyBuilder,
    #[case] message: &str,
) {
    let env = Env::start().await;

    let error = change(env.builder()).build().unwrap_err();

    assert!(error.to_string().contains(message), "{error}");
}

#[tokio::test]
async fn the_proxy_needs_a_store() {
    let env = Env::start().await;
    let upstream = &env.upstream;
    let builder = fastmcp_oauth::OAuthProxy::builder(
        upstream.endpoint("/authorize"),
        upstream.endpoint("/token"),
        "upstream-client",
        upstream.verifier(),
        BASE,
    )
    .upstream_client_secret("s")
    .consent(Consent::Disabled)
    .insecure_allow_any_client_redirect_uri(true);

    let error = builder.build().unwrap_err();

    assert!(error.to_string().contains("needs a store"), "{error}");
}

#[rstest]
#[case::no_client_id("", Some("s"), "upstream client ID is required")]
#[case::no_key("upstream-client", None, "needs a jwt_signing_key")]
#[tokio::test]
async fn the_proxy_needs_a_client_and_a_key(
    #[case] client_id: &str,
    #[case] secret: Option<&str>,
    #[case] message: &str,
) {
    let env = Env::start().await;
    let upstream = &env.upstream;
    let mut builder = fastmcp_oauth::OAuthProxy::builder(
        upstream.endpoint("/authorize"),
        upstream.endpoint("/token"),
        client_id,
        upstream.verifier(),
        BASE,
    )
    .store(env.store.clone())
    .consent(Consent::Disabled)
    .insecure_allow_any_client_redirect_uri(true);
    if let Some(secret) = secret {
        builder = builder.upstream_client_secret(secret);
    }

    let error = builder.build().unwrap_err();

    assert!(error.to_string().contains(message), "{error}");
}

#[rstest]
#[case::empty_patterns(Some(&[][..]), false)]
#[case::patterns(Some(&["http://localhost:*"][..]), false)]
#[case::insecure(None, true)]
#[tokio::test]
async fn the_proxy_builds_with_patterns_or_the_insecure_flag(
    #[case] patterns: Option<&[&str]>,
    #[case] insecure: bool,
) {
    let env = Env::start().await;
    let mut builder = env
        .builder()
        .insecure_allow_any_client_redirect_uri(insecure);
    if let Some(patterns) = patterns {
        builder = builder.allowed_client_redirect_uris(patterns.iter().copied());
    }

    assert!(builder.build().is_ok());
}

/// A proxy that allows only loopback redirect URIs.
fn loopback_only(env: &Env) -> crate::support::Proxy<'_> {
    let builder = env
        .builder()
        .insecure_allow_any_client_redirect_uri(false)
        .allowed_client_redirect_uris(["http://localhost:*"]);
    env.serve(builder)
}

#[rstest]
#[case::matching(REDIRECT, StatusCode::CREATED)]
#[case::not_matching("https://evil.example.com/cb", StatusCode::BAD_REQUEST)]
#[tokio::test]
async fn a_client_registers_only_redirect_uris_the_patterns_allow(
    #[case] redirect: &str,
    #[case] expected: StatusCode,
) {
    let env = Env::start().await;
    let proxy = loopback_only(&env);

    let answer = proxy
        .register_with(&format!(r#"{{"redirect_uris": ["{redirect}"]}}"#))
        .await;

    assert_eq!(answer.status, expected, "{}", answer.body);
}

#[rstest]
#[case::native_default(
    r#""redirect_uris": ["http://127.0.0.1:3000/cb"]"#,
    StatusCode::CREATED
)]
#[case::native_remote_http(
    r#""redirect_uris": ["http://app.example.com/cb"]"#,
    StatusCode::BAD_REQUEST
)]
#[case::web_https(
    r#""redirect_uris": ["https://app.example.com/cb"], "application_type": "web""#,
    StatusCode::CREATED
)]
#[case::web_loopback(
    r#""redirect_uris": ["http://127.0.0.1:3000/cb"], "application_type": "web""#,
    StatusCode::BAD_REQUEST
)]
#[tokio::test]
async fn a_client_registers_redirect_uris_its_application_type_allows(
    #[case] metadata: &str,
    #[case] expected: StatusCode,
) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    let answer = proxy.register_with(&format!("{{{metadata}}}")).await;

    assert_eq!(answer.status, expected, "{}", answer.body);
}

#[tokio::test]
async fn a_registered_client_is_public() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    let answer = proxy
        .register_with(&format!(
            r#"{{"redirect_uris": ["{REDIRECT}"], "token_endpoint_auth_method": "client_secret_post"}}"#
        ))
        .await;

    assert_eq!(
        (
            answer.text("token_endpoint_auth_method"),
            answer.json().get("client_secret")
        ),
        ("none".to_owned(), None)
    );
}

#[tokio::test]
async fn the_proxy_patterns_apply_to_clients_registered_before_them() {
    let env = Env::start().await;
    let open = env.serve(env.builder());
    let answer = open
        .register_with(r#"{"redirect_uris": ["https://evil.example.com/cb"]}"#)
        .await;
    let proxy = loopback_only(&env);

    let authorize = proxy
        .get(&format!(
            "/authorize?response_type=code&client_id={}&redirect_uri=https%3A%2F%2Fevil.example.com%2Fcb&code_challenge=x&code_challenge_method=S256",
            answer.text("client_id")
        ))
        .await;

    assert_eq!(
        authorize.status,
        StatusCode::BAD_REQUEST,
        "{}",
        authorize.body
    );
}

/// A redirect URI with userinfo reads as another host on the consent page,
/// and no real client needs one, so the proxy refuses it however it is
/// configured.
#[rstest]
#[case::insecure_any(|b: OAuthProxyBuilder| b)]
#[case::patterns(|b: OAuthProxyBuilder| b.allowed_client_redirect_uris(["http://localhost:*"]))]
#[case::consent(|b: OAuthProxyBuilder| b.consent(Consent::Required).insecure_allow_any_client_redirect_uri(false))]
#[tokio::test]
async fn a_client_cannot_register_a_redirect_uri_with_userinfo(
    #[case] change: fn(OAuthProxyBuilder) -> OAuthProxyBuilder,
) {
    let env = Env::start().await;
    let proxy = env.serve(change(env.builder()));

    let answer = proxy
        .register_with(r#"{"redirect_uris": ["http://evil.example@localhost:3000/cb"]}"#)
        .await;

    assert_eq!(
        (answer.status, answer.text("error_description")),
        (
            StatusCode::BAD_REQUEST,
            "Redirect URI 'http://evil.example@localhost:3000/cb' must not contain userinfo."
                .to_owned()
        )
    );
}

/// Without patterns nothing has checked the redirect URI of a request that
/// fails, so the error is shown, never sent to it.
#[rstest]
#[case::without_patterns(false, StatusCode::BAD_REQUEST, "")]
#[case::with_patterns(true, StatusCode::FOUND, "invalid_scope")]
#[tokio::test]
async fn an_authorization_error_goes_to_the_client_only_when_patterns_checked_it(
    #[case] patterns: bool,
    #[case] status: StatusCode,
    #[case] redirected: &str,
) {
    let env = Env::start().await;
    let mut builder = env.builder();
    if patterns {
        builder = builder.allowed_client_redirect_uris(["http://localhost:*"]);
    }
    let proxy = env.serve(builder);
    let client_id = proxy.register().await;

    let answer = proxy
        .authorize_with(&client_id, &[("scope", "unregistered")])
        .await;

    assert_eq!(answer.status, status, "{}", answer.body);
    let location = answer
        .headers
        .get("location")
        .map(|_| answer.location_param("error"));
    assert_eq!(location.unwrap_or_default(), redirected);
}

#[rstest]
#[case::insecure_any(None, REDIRECT, StatusCode::FOUND)]
#[case::userinfo(None, "http://evil.example@localhost:3000/cb", StatusCode::BAD_REQUEST)]
#[case::userinfo_matching(
    Some("http://*@localhost:*"),
    "http://evil.example@localhost:3000/cb",
    StatusCode::BAD_REQUEST
)]
#[case::matching(Some("http://localhost:*"), REDIRECT, StatusCode::FOUND)]
#[case::not_matching(
    Some("http://localhost:*"),
    "https://evil.example.com/cb",
    StatusCode::BAD_REQUEST
)]
#[tokio::test]
async fn the_upstream_client_id_authorizes_with_redirect_uris_the_patterns_allow(
    #[case] pattern: Option<&str>,
    #[case] redirect: &str,
    #[case] expected: StatusCode,
) {
    let env = Env::start().await;
    let mut builder = env.builder();
    if let Some(pattern) = pattern {
        builder = builder
            .insecure_allow_any_client_redirect_uri(false)
            .allowed_client_redirect_uris([pattern]);
    }
    let proxy = env.serve(builder);
    let query = encode(&[
        ("response_type", "code"),
        ("client_id", "upstream-client"),
        ("redirect_uri", redirect),
        ("code_challenge", "x"),
        ("code_challenge_method", "S256"),
    ]);

    let answer = proxy.get(&format!("/authorize?{query}")).await;

    assert_eq!(answer.status, expected, "{}", answer.body);
}

#[rstest]
#[case::another_base("http://localhost:9000", None)]
#[case::another_resource(BASE, Some("http://localhost:8000/other"))]
#[tokio::test]
async fn a_code_is_redeemed_only_at_the_proxy_and_resource_that_issued_it(
    #[case] base: &str,
    #[case] resource_base: Option<&str>,
) {
    let env = Env::start().await;
    let issuing = env.serve(env.builder());
    let mut builder = env.builder_at(base);
    if let Some(resource_base) = resource_base {
        builder = builder.resource_base_url(resource_base);
    }
    let other = env.serve(builder);
    let client_id = issuing.register().await;
    let code = issuing.code(&client_id).await;

    let answer = other.exchange(&client_id, &code).await;

    assert_eq!(answer.text("error"), "invalid_grant", "{}", answer.body);
}

#[rstest]
#[case::at_the_cap(4096, "")]
#[case::over_it(4097, "invalid_request")]
#[tokio::test]
async fn a_client_state_is_kept_only_up_to_four_kib(#[case] length: usize, #[case] error: &str) {
    let env = Env::start().await;
    let proxy = env.serve(
        env.builder()
            .allowed_client_redirect_uris(["http://localhost:*"]),
    );
    let client_id = proxy.register().await;
    let (challenge, state) = (challenge(VERIFIER), "s".repeat(length));
    let form = [
        ("response_type", "code"),
        ("client_id", client_id.as_str()),
        ("redirect_uri", REDIRECT),
        ("code_challenge", challenge.as_str()),
        ("code_challenge_method", "S256"),
        ("state", state.as_str()),
    ];

    let answer = proxy.post("/authorize", &form).await;

    assert_eq!(
        (answer.status, answer.location_param("error").as_str()),
        (StatusCode::FOUND, error)
    );
}

#[tokio::test]
async fn a_client_with_several_redirect_uris_must_name_one() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let metadata = r#"{"redirect_uris": ["http://localhost:3000/a", "http://localhost:3000/b"]}"#;
    let client_id = proxy.register_with(metadata).await.text("client_id");
    let challenge = challenge(VERIFIER);
    let query = [
        ("response_type", "code"),
        ("client_id", client_id.as_str()),
        ("code_challenge", challenge.as_str()),
        ("code_challenge_method", "S256"),
    ];

    let answer = proxy.get(&format!("/authorize?{}", encode(&query))).await;

    assert_eq!(answer.status, StatusCode::BAD_REQUEST, "{}", answer.body);
}

#[tokio::test]
async fn a_refresh_token_is_redeemed_only_at_the_resource_that_issued_it() {
    let env = Env::start().await;
    let issuing = env.serve(env.builder());
    let other = env.serve(
        env.builder()
            .resource_base_url("http://localhost:8000/other"),
    );
    let (client_id, tokens) = issuing.login().await;

    let answer = other
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(
        answer.text("error_description"),
        "Invalid refresh token",
        "{}",
        answer.body
    );
}

#[tokio::test]
async fn a_token_for_another_resource_is_refused() {
    let env = Env::start().await;
    let issuing = env.serve(env.builder());
    let other = env.serve(
        env.builder()
            .resource_base_url("http://localhost:8000/other"),
    );

    let (_, tokens) = issuing.login().await;

    assert_eq!(other.verify(&tokens.text("access_token")).await, "refused");
}

#[tokio::test]
async fn a_refresh_token_is_not_an_access_token() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    let (_, tokens) = proxy.login().await;

    assert_eq!(proxy.verify(&tokens.text("refresh_token")).await, "refused");
}

#[tokio::test]
async fn a_proxy_whose_routes_are_not_built_accepts_no_tokens() {
    use fastmcp::auth::AuthProvider as _;
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (_, tokens) = proxy.login().await;
    let unrouted = env.builder().build().unwrap();

    let verified = unrouted.verify_token(&tokens.text("access_token")).await;

    assert!(verified.is_err());
}
