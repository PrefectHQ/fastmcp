//! `OidcProxyBuilder`: a proxy configured from the provider's discovery
//! document.

use std::time::{Duration, SystemTime};

use axum::http::StatusCode;
use fastmcp_auth::{Algorithm, testing::FakeIdp};
use fastmcp_oauth::{
    Consent, DiscoveryOptions, OAuthProxyBuilder, OidcConfiguration, OidcProxyBuilder,
};
use rstest::rstest;
use serde_json::{Value, json};

use crate::support::{BASE, Env, SIGNING_KEY};

/// A discovery document for the fake provider that follows the rules, with
/// its keys at `jwks_uri`.
fn document(env: &Env, jwks_uri: &str) -> Value {
    let upstream = &env.upstream;
    json!({
        "issuer": upstream.issuer(),
        "authorization_endpoint": upstream.endpoint("/authorize"),
        "token_endpoint": upstream.endpoint("/token"),
        "revocation_endpoint": upstream.endpoint("/revoke"),
        "service_documentation": "https://docs.example.com",
        "jwks_uri": jwks_uri,
        "response_types_supported": ["code"],
        "subject_types_supported": ["public"],
        "id_token_signing_alg_values_supported": ["RS256"],
    })
}

/// Serves `document` as the fake provider's discovery document.
fn serve_document(env: &Env, document: &Value) {
    let body = document.to_string();
    env.upstream.script(|s| s.discovery = Some((200, body)));
}

fn oidc(env: &Env) -> OidcProxyBuilder {
    OidcProxyBuilder::new(env.upstream.config_url(), "upstream-client", BASE)
}

/// The rest of a proxy's options, as the test fixture sets them.
fn finish(env: &Env, builder: OAuthProxyBuilder) -> OAuthProxyBuilder {
    builder
        .upstream_client_secret("upstream-secret")
        .store(env.store.clone())
        .jwt_signing_key_bytes(SIGNING_KEY)
        .consent(Consent::Disabled)
        .insecure_allow_any_client_redirect_uri(true)
        .clock(env.clock.clone())
}

/// An ID token for the fake provider's user, signed by `idp`.
fn id_token(env: &Env, idp: &FakeIdp, audience: &str) -> String {
    let now = SystemTime::now()
        .duration_since(SystemTime::UNIX_EPOCH)
        .unwrap()
        .as_secs();
    idp.token(&json!({
        "iss": env.upstream.issuer(),
        "aud": audience,
        "sub": "id-user",
        "iat": now,
        "exp": now + 3600,
    }))
}

#[tokio::test]
async fn a_proxy_verifying_id_tokens_runs_the_flow() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    serve_document(&env, &document(&env, &idp.jwks_uri()));
    let token = id_token(&env, &idp, "upstream-client");
    env.upstream.script(|s| s.id_token = Some(token));
    let builder = oidc(&env)
        .verify_id_token(true)
        .required_scopes(["read"])
        .audience("https://api.example.com")
        .discover()
        .await
        .unwrap();
    let proxy = env.serve(finish(&env, builder));

    let client_id = proxy.register().await;
    let location = proxy.upstream_location(&client_id).await;
    let code = proxy.code(&client_id).await;
    let tokens = proxy.exchange(&client_id, &code).await;
    let metadata = proxy
        .get("/.well-known/oauth-authorization-server")
        .await
        .json();

    assert_eq!(
        (
            proxy.verify(&tokens.text("access_token")).await,
            location.contains("audience=https%3A%2F%2Fapi.example.com"),
            metadata["service_documentation"].as_str(),
            metadata["revocation_endpoint"].as_str(),
            proxy
                .oauth
                .oidc_configuration()
                .and_then(|c| c.issuer.clone()),
        ),
        (
            "id-user".to_owned(),
            true,
            Some("https://docs.example.com/"),
            Some("http://localhost:8000/revoke"),
            Some(env.upstream.issuer()),
        )
    );
}

#[tokio::test]
async fn a_grant_without_an_id_token_is_refused() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    serve_document(&env, &document(&env, &idp.jwks_uri()));
    let builder = oidc(&env).verify_id_token(true).discover().await.unwrap();
    let proxy = env.serve(finish(&env, builder));

    let (_, tokens) = proxy.login().await;

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, "refused");
}

#[tokio::test]
async fn the_default_verifier_checks_the_providers_access_tokens() {
    let env = Env::start().await;
    let idp = FakeIdp::start().await.unwrap();
    serve_document(&env, &document(&env, &idp.jwks_uri()));
    let builder = oidc(&env)
        .algorithm(Algorithm::RS256)
        .audience("https://api.example.com")
        .required_scopes(["read"])
        .discovery(DiscoveryOptions::new().http_client(reqwest::Client::new()))
        .discover()
        .await
        .unwrap();
    let proxy = env.serve(finish(&env, builder));

    let (_, tokens) = proxy.login().await;

    // The fake provider's access tokens are not JWTs.
    assert_eq!(proxy.verify(&tokens.text("access_token")).await, "refused");
}

#[tokio::test]
async fn a_custom_verifier_checks_the_tokens_and_the_document_is_fetched_once() {
    let env = Env::start().await;
    serve_document(&env, &document(&env, "https://keys.example.com"));
    let _first = oidc(&env).discover().await.unwrap();
    let builder = oidc(&env)
        .verifier(env.upstream.verifier())
        .discover()
        .await
        .unwrap();
    let proxy = env.serve(finish(&env, builder));

    let (_, tokens) = proxy.login().await;

    assert_eq!(
        (
            proxy.verify(&tokens.text("access_token")).await,
            env.upstream.discovery_requests()
        ),
        (crate::upstream::SUBJECT.to_owned(), 1)
    );
}

#[tokio::test]
async fn a_cached_document_expires_after_five_minutes() {
    let env = Env::start().await;
    serve_document(&env, &document(&env, "https://keys.example.com"));
    let options = DiscoveryOptions::new()
        .clock(env.clock.clone())
        .timeout(Duration::from_secs(5));
    let url = env.upstream.config_url();

    OidcConfiguration::fetch(&url, &options).await.unwrap();
    env.clock.advance(Duration::from_secs(300));
    OidcConfiguration::fetch(&url, &options).await.unwrap();

    assert_eq!(env.upstream.discovery_requests(), 2);
}

fn with_algorithm(builder: OidcProxyBuilder) -> OidcProxyBuilder {
    builder.algorithm(Algorithm::RS256)
}

fn with_scopes(builder: OidcProxyBuilder) -> OidcProxyBuilder {
    builder.required_scopes(["read"])
}

#[rstest]
#[case::algorithm(with_algorithm, "Cannot specify algorithm")]
#[case::scopes(with_scopes, "Cannot specify required_scopes")]
#[tokio::test]
async fn a_custom_verifier_cannot_be_configured_further(
    #[case] change: fn(OidcProxyBuilder) -> OidcProxyBuilder,
    #[case] message: &str,
) {
    let env = Env::start().await;

    let error = change(oidc(&env).verifier(env.upstream.verifier()))
        .discover()
        .await
        .unwrap_err();

    assert!(error.to_string().contains(message), "{error}");
}

#[tokio::test]
async fn a_config_url_is_required() {
    let error = OidcProxyBuilder::new("", "c", BASE)
        .discover()
        .await
        .unwrap_err();

    assert!(
        error.to_string().contains("Missing required config URL"),
        "{error}"
    );
}

#[rstest]
#[case::no_issuer(
    "issuer",
    Value::Null,
    "Missing required configuration metadata: issuer"
)]
#[case::no_jwks(
    "jwks_uri",
    Value::Null,
    "Missing required configuration metadata: jwks_uri"
)]
#[case::bad_token_endpoint("token_endpoint", json!("ftp://idp/token"), "Invalid URL for configuration metadata: token_endpoint")]
#[case::not_a_url("authorization_endpoint", json!("nope"), "Invalid URL for configuration metadata: authorization_endpoint")]
#[case::no_response_types("response_types_supported", json!([]), "Missing required configuration metadata: response_types_supported")]
#[case::no_algorithms(
    "id_token_signing_alg_values_supported",
    Value::Null,
    "Missing required configuration metadata: id_token_signing_alg_values_supported"
)]
#[case::other_issuer("issuer", json!("https://evil.example.com"), "names the issuer")]
#[case::not_a_document("issuer", json!(5), "is not valid")]
#[tokio::test]
async fn a_document_that_breaks_the_rules_is_refused(
    #[case] member: &str,
    #[case] value: Value,
    #[case] message: &str,
) {
    let env = Env::start().await;
    let mut document = document(&env, "https://keys.example.com");
    document[member] = value;
    serve_document(&env, &document);

    let error = oidc(&env).discover().await.unwrap_err();

    assert!(error.to_string().contains(message), "{error}");
}

#[rstest]
#[case::issuer(DiscoveryOptions::new().skip_issuer_check(true), "issuer", json!("https://other.example.com"))]
#[case::strict(DiscoveryOptions::new().skip_strict_checks(true), "subject_types_supported", Value::Null)]
#[tokio::test]
async fn a_document_is_accepted_with_its_check_skipped(
    #[case] options: DiscoveryOptions,
    #[case] member: &str,
    #[case] value: Value,
) {
    let env = Env::start().await;
    let mut document = document(&env, "https://keys.example.com");
    document[member] = value;
    serve_document(&env, &document);

    assert!(oidc(&env).discovery(options).discover().await.is_ok());
}

#[tokio::test]
async fn a_document_accepted_without_the_issuer_check_is_not_served_to_one_with_it() {
    let env = Env::start().await;
    let mut document = document(&env, "https://keys.example.com");
    document["issuer"] = json!("https://other.example.com");
    serve_document(&env, &document);
    let url = env.upstream.config_url();
    let skipped = DiscoveryOptions::new().skip_issuer_check(true);
    let accepted = OidcConfiguration::fetch(&url, &skipped).await;

    let checked = OidcConfiguration::fetch(&url, &DiscoveryOptions::new()).await;

    assert_eq!((accepted.is_ok(), checked.is_ok()), (true, false));
}

#[rstest]
#[case::no_token_endpoint("token_endpoint", "Missing required OIDC endpoints")]
#[case::no_issuer("issuer", "names no issuer")]
#[tokio::test]
async fn a_lax_document_still_needs_endpoints_and_an_issuer(
    #[case] member: &str,
    #[case] message: &str,
) {
    let env = Env::start().await;
    let mut document = document(&env, "https://keys.example.com");
    document[member] = Value::Null;
    serve_document(&env, &document);
    let options = DiscoveryOptions::new().skip_strict_checks(true);

    let error = oidc(&env).discovery(options).discover().await.unwrap_err();

    assert!(error.to_string().contains(message), "{error}");
}

#[rstest]
#[case::not_found(404, "{}".to_owned(), "status 404")]
#[case::too_large(200, format!("{{\"x\": \"{}\"}}", "a".repeat(1 << 20)), "larger than")]
#[tokio::test]
async fn a_document_that_cannot_be_fetched_is_refused(
    #[case] status: u16,
    #[case] body: String,
    #[case] message: &str,
) {
    let env = Env::start().await;
    env.upstream.script(|s| s.discovery = Some((status, body)));

    let error = oidc(&env).discover().await.unwrap_err();

    assert!(error.to_string().contains(message), "{error}");
}

#[tokio::test]
async fn an_unreachable_provider_is_refused() {
    let builder = OidcProxyBuilder::new(
        "http://127.0.0.1:1/.well-known/openid-configuration",
        "c",
        BASE,
    );

    let error = builder.discover().await.unwrap_err();

    assert!(
        error
            .to_string()
            .contains("unable to get OIDC configuration"),
        "{error}"
    );
}

#[tokio::test]
async fn a_verifier_that_cannot_be_built_is_refused() {
    let env = Env::start().await;
    serve_document(&env, &document(&env, "https://keys.example.com"));
    let options = DiscoveryOptions::new().http_client(reqwest::Client::new());
    let builder = oidc(&env).discovery(options).algorithm(Algorithm::HS256);

    assert!(builder.discover().await.is_err());
}

/// A multi-tenant issuer, such as Azure's, stands for every tenant's
/// issuer, so the application names the tenants in a verifier of its own.
#[rstest]
#[case::default_verifier(false, Some("stands for many tenants"))]
#[case::own_verifier(true, None)]
#[tokio::test]
async fn a_multi_tenant_issuer_needs_a_verifier_of_the_applications(
    #[case] own_verifier: bool,
    #[case] refusal: Option<&str>,
) {
    let env = Env::start().await;
    let mut document = document(&env, "https://keys.example.com");
    document["issuer"] = json!(format!("{}/{{tenantid}}", env.upstream.url));
    serve_document(&env, &document);
    let options = DiscoveryOptions::new().http_client(reqwest::Client::new());
    let mut builder = oidc(&env).discovery(options);
    if own_verifier {
        builder = builder.verifier(env.upstream.verifier());
    }

    let built = builder.discover().await;

    let error = built.err().map(|error| error.to_string());
    assert_eq!(
        error
            .as_deref()
            .map(|e| refusal.is_some_and(|r| e.contains(r))),
        refusal.map(|_| true),
        "{error:?}"
    );
}

#[tokio::test]
async fn a_proxy_builder_debug_names_the_provider() {
    let env = Env::start().await;
    let printed = format!("{:?} {:?}", oidc(&env), env.builder());

    assert!(printed.contains("upstream-client"), "{printed}");
}

#[tokio::test]
async fn the_proxy_serves_its_callback() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    assert_eq!(
        proxy.get("/auth/callback").await.status,
        StatusCode::BAD_REQUEST
    );
}
