//! The proxy's options, and the redirect URIs each kind of client may use.

use std::time::Duration;

use axum::http::StatusCode;
use fastmcp::auth::AuthProvider as _;
use fastmcp_oauth::{Consent, cimd::CimdClientManager};
use rstest::rstest;
use serde_json::json;

use crate::{
    support::{BASE, Env, REDIRECT, encode},
    upstream::SUBJECT,
};

#[tokio::test]
async fn the_metadata_advertises_the_issuer_and_valid_scopes() {
    let env = Env::start().await;
    let builder = env
        .builder()
        .issuer_url("https://auth.example.com")
        .valid_scopes(["read", "write"])
        .required_scopes(["read"]);
    let proxy = env.serve(builder);

    let metadata = proxy
        .get("/.well-known/oauth-authorization-server")
        .await
        .json();

    assert_eq!(
        (
            &metadata["issuer"],
            &metadata["scopes_supported"],
            proxy.oauth.required_scopes(),
            proxy.oauth.scopes_supported(),
        ),
        (
            &json!("https://auth.example.com/"),
            &json!(["read", "write"]),
            vec!["read".to_owned()],
            vec!["read".to_owned(), "write".to_owned()],
        )
    );
}

#[tokio::test]
async fn a_requested_scope_goes_upstream() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().valid_scopes(["read", "write"]));
    let client_id = proxy.register().await;

    let answer = proxy
        .authorize_with(&client_id, &[("scope", "write")])
        .await;

    assert_eq!(answer.location_param("scope"), "write");
}

#[rstest]
#[case::default(None, true)]
#[case::own_manager(Some(true), true)]
#[case::disabled(Some(false), false)]
#[tokio::test]
async fn the_proxy_resolves_client_id_documents_unless_disabled(
    #[case] enabled: Option<bool>,
    #[case] advertised: bool,
) {
    let env = Env::start().await;
    let mut builder = env.builder();
    builder = match enabled {
        Some(true) => builder.cimd(CimdClientManager::new()),
        Some(false) => builder.cimd_enabled(false),
        None => builder,
    };
    let proxy = env.serve(builder);

    let metadata = proxy
        .get("/.well-known/oauth-authorization-server")
        .await
        .json();

    assert_eq!(
        metadata["client_id_metadata_document_supported"] == json!(true),
        advertised
    );
}

#[tokio::test]
async fn the_proxy_calls_upstream_with_a_given_client() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().http_client(reqwest::Client::new()));

    let (_, tokens) = proxy.login().await;

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, SUBJECT);
}

#[tokio::test]
async fn a_registration_in_use_is_kept_past_its_ttl() {
    let env = Env::start().await;
    let proxy = env.serve(
        env.builder()
            .client_registration_ttl(Duration::from_secs(100)),
    );
    let client_id = proxy.register().await;
    let unused = proxy.register().await;
    env.clock.advance(Duration::from_secs(90));
    proxy
        .exchange(&client_id, &proxy.code(&client_id).await)
        .await;
    env.clock.advance(Duration::from_secs(90));

    let used = proxy.authorize_with(&client_id, &[]).await;
    let expired = proxy.authorize_with(&unused, &[]).await;

    assert_eq!(
        (used.status, expired.status),
        (StatusCode::FOUND, StatusCode::BAD_REQUEST)
    );
}

#[tokio::test]
async fn a_passphrase_signs_the_proxy_tokens() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().jwt_signing_key("a passphrase"));

    let (_, tokens) = proxy.login().await;

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, SUBJECT);
}

#[tokio::test]
async fn the_proxy_prints_without_secrets() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().consent(Consent::External));

    let printed = format!("{:?}", proxy.oauth);

    assert_eq!(
        (
            printed.contains("upstream-client"),
            printed.contains("upstream-secret")
        ),
        (true, false)
    );
}

/// `client_id`'s authorization request for `redirect_uri`, or for none.
async fn authorize(
    proxy: &crate::support::Proxy<'_>,
    client_id: &str,
    redirect_uri: Option<&str>,
) -> StatusCode {
    let mut query = vec![
        ("response_type", "code"),
        ("client_id", client_id),
        ("code_challenge", "x"),
        ("code_challenge_method", "S256"),
    ];
    query.extend(redirect_uri.map(|uri| ("redirect_uri", uri)));
    proxy
        .get(&format!("/authorize?{}", encode(&query)))
        .await
        .status
}

#[rstest]
#[case::its_one_uri(None, StatusCode::FOUND)]
#[case::another_port(Some("http://localhost:4000/callback"), StatusCode::FOUND)]
#[case::another_path(Some("http://localhost:3000/elsewhere"), StatusCode::BAD_REQUEST)]
#[case::unsafe_scheme(Some("javascript:alert(1)"), StatusCode::BAD_REQUEST)]
#[tokio::test]
async fn a_registered_client_uses_its_redirect_uri(
    #[case] redirect_uri: Option<&str>,
    #[case] expected: StatusCode,
) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;

    assert_eq!(authorize(&proxy, &client_id, redirect_uri).await, expected);
}

#[tokio::test]
async fn a_registered_uri_the_patterns_no_longer_allow_is_refused() {
    let env = Env::start().await;
    let open = env.serve(env.builder());
    let answer = open
        .register_with(r#"{"redirect_uris": ["https://evil.example.com/cb"]}"#)
        .await;
    let builder = env
        .builder()
        .insecure_allow_any_client_redirect_uri(false)
        .allowed_client_redirect_uris(["http://localhost:*"]);
    let proxy = env.serve(builder);

    assert_eq!(
        authorize(&proxy, &answer.text("client_id"), None).await,
        StatusCode::BAD_REQUEST
    );
}

#[rstest]
#[case::loopback(REDIRECT, StatusCode::FOUND)]
#[case::remote_http("http://evil.example.com/cb", StatusCode::BAD_REQUEST)]
#[tokio::test]
async fn the_upstream_client_id_uses_only_loopback_http(
    #[case] redirect_uri: &str,
    #[case] expected: StatusCode,
) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    assert_eq!(
        authorize(&proxy, "upstream-client", Some(redirect_uri)).await,
        expected
    );
}

#[tokio::test]
async fn a_discovery_options_debug_hides_its_clock() {
    let env = Env::start().await;
    let options = fastmcp_oauth::DiscoveryOptions::new().clock(env.clock.clone());

    assert!(format!("{options:?}").contains("clock: Some(Clock)"));
}

#[tokio::test]
async fn a_proxy_built_without_revocation_or_documentation_serves_neither() {
    let env = Env::start().await;
    let upstream = &env.upstream;
    let document = json!({
        "issuer": upstream.issuer(),
        "authorization_endpoint": upstream.endpoint("/authorize"),
        "token_endpoint": upstream.endpoint("/token"),
        "jwks_uri": "https://keys.example.com",
        "response_types_supported": ["code"],
        "subject_types_supported": ["public"],
        "id_token_signing_alg_values_supported": ["RS256"],
    });
    upstream.script(|s| s.discovery = Some((200, document.to_string())));
    let builder =
        fastmcp_oauth::OidcProxyBuilder::new(upstream.config_url(), "upstream-client", BASE)
            .verifier(upstream.verifier())
            .discover()
            .await
            .unwrap()
            .upstream_client_secret("s")
            .store(env.store.clone())
            .consent(Consent::Disabled)
            .insecure_allow_any_client_redirect_uri(true);
    let proxy = env.serve(builder);

    let metadata = proxy
        .get("/.well-known/oauth-authorization-server")
        .await
        .json();

    assert_eq!(
        (
            metadata.get("revocation_endpoint"),
            metadata.get("service_documentation")
        ),
        (None, None)
    );
}

#[tokio::test]
async fn the_upstream_client_id_gets_tokens_with_a_registration_ttl() {
    let env = Env::start().await;
    let proxy = env.serve(
        env.builder()
            .client_registration_ttl(Duration::from_secs(100)),
    );

    let code = proxy.code("upstream-client").await;
    let tokens = proxy.exchange("upstream-client", &code).await;

    assert_eq!(tokens.status, StatusCode::OK, "{}", tokens.body);
}
