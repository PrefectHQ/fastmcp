//! `IntrospectionTokenVerifier` against a fake identity provider.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::time::Duration;

use fastmcp::auth::{AuthProvider, VerifyError};
use fastmcp_auth::{
    ClientAuthMethod, IntrospectionTokenVerifier, IntrospectionTokenVerifierBuilder,
    testing::{FakeIdp, Fault},
};
use rstest::rstest;
use serde_json::json;

/// An identity provider that answers for `opaque` and accepts only the
/// client `api` with a secret that form encoding escapes.
async fn idp() -> FakeIdp {
    let idp = FakeIdp::start().await.unwrap();
    idp.require_client("api", "s3 cret:/");
    let response = json!({"active": true, "client_id": "client-1", "sub": "user-1", "scope": "read write", "exp": 4_102_444_800_i64});
    idp.activate("opaque", response);
    idp
}

fn builder(idp: &FakeIdp) -> IntrospectionTokenVerifierBuilder {
    IntrospectionTokenVerifier::builder(idp.introspection_url(), "api", "s3 cret:/")
}

fn refusal(result: Result<fastmcp::AccessToken, VerifyError>) -> String {
    match result {
        Err(VerifyError::Invalid(reason)) => reason,
        other => format!("not refused: {other:?}"),
    }
}

#[rstest]
#[case::basic(ClientAuthMethod::ClientSecretBasic)]
#[case::post(ClientAuthMethod::ClientSecretPost)]
#[tokio::test]
async fn an_active_token_verifies_with_either_client_authentication(
    #[case] method: ClientAuthMethod,
) {
    let idp = idp().await;
    let verifier = builder(&idp).client_auth_method(method).build().unwrap();

    let verified = verifier.verify_token("opaque").await.unwrap();

    assert_eq!(
        (
            verified.client_id.as_str(),
            verified.scopes,
            verified.expires_at
        ),
        (
            "client-1",
            vec!["read".to_owned(), "write".to_owned()],
            Some(4_102_444_800)
        )
    );
}

#[rstest]
#[case::unknown_token("stranger", "the token is not active")]
#[tokio::test]
async fn a_token_the_endpoint_does_not_know_is_refused(#[case] token: &str, #[case] reason: &str) {
    let idp = idp().await;
    let verifier = builder(&idp).build().unwrap();

    assert_eq!(refusal(verifier.verify_token(token).await), reason);
}

#[tokio::test]
async fn wrong_client_credentials_refuse_the_token() {
    let idp = idp().await;
    let verifier = IntrospectionTokenVerifier::builder(idp.introspection_url(), "api", "wrong")
        .build()
        .unwrap();

    assert_eq!(
        refusal(verifier.verify_token("opaque").await),
        "introspection failed: HTTP 401"
    );
}

#[rstest]
#[case::server_error(Fault::ServerError, "introspection failed: HTTP 500")]
#[case::not_json(
    Fault::MalformedJson,
    "introspection failed: the response is not a JSON object"
)]
#[tokio::test]
async fn an_endpoint_that_fails_refuses_the_token(#[case] fault: Fault, #[case] reason: &str) {
    let idp = idp().await;
    idp.set_fault(fault);
    let verifier = builder(&idp).build().unwrap();

    assert_eq!(refusal(verifier.verify_token("opaque").await), reason);
}

#[tokio::test]
async fn an_endpoint_that_never_answers_times_out() {
    let idp = idp().await;
    idp.set_fault(Fault::Slow);
    let verifier = builder(&idp)
        .timeout(Duration::from_millis(50))
        .build()
        .unwrap();

    let refused = refusal(verifier.verify_token("opaque").await);

    assert!(refused.starts_with("introspection failed: "), "{refused}");
}

#[tokio::test]
async fn a_response_over_a_mebibyte_is_refused() {
    let idp = idp().await;
    idp.activate(
        "huge",
        json!({"active": true, "padding": "x".repeat(1 << 20)}),
    );
    let verifier = builder(&idp).build().unwrap();

    let refused = refusal(verifier.verify_token("huge").await);

    assert_eq!(refused, "introspection failed: the response is too large");
}

#[rstest]
#[case::without_a_cache(builder_without_cache, 2)]
#[case::with_a_cache(builder_with_cache, 1)]
#[case::with_the_default_cap(builder_with_default_cap, 1)]
#[tokio::test]
async fn a_cache_answers_a_repeated_token_without_asking(
    #[case] configure: fn(IntrospectionTokenVerifierBuilder) -> IntrospectionTokenVerifierBuilder,
    #[case] requests: usize,
) {
    let idp = idp().await;
    let verifier = configure(builder(&idp)).build().unwrap();

    for _ in 0..2 {
        verifier.verify_token("opaque").await.unwrap();
    }

    assert_eq!(idp.requests(&idp.introspection_url()), requests);
}

fn builder_without_cache(
    builder: IntrospectionTokenVerifierBuilder,
) -> IntrospectionTokenVerifierBuilder {
    builder
}

fn builder_with_cache(
    builder: IntrospectionTokenVerifierBuilder,
) -> IntrospectionTokenVerifierBuilder {
    builder
        .cache_ttl(Duration::from_secs(60))
        .max_cache_size(10)
}

fn builder_with_default_cap(
    builder: IntrospectionTokenVerifierBuilder,
) -> IntrospectionTokenVerifierBuilder {
    builder.cache_ttl(Duration::from_secs(60)).max_cache_size(0)
}

#[tokio::test]
async fn a_failure_is_not_cached() {
    let idp = idp().await;
    let verifier = builder(&idp)
        .cache_ttl(Duration::from_secs(60))
        .build()
        .unwrap();
    idp.set_fault(Fault::ServerError);
    drop(verifier.verify_token("opaque").await);
    idp.set_fault(Fault::Healthy);

    assert!(verifier.verify_token("opaque").await.is_ok());
}

#[tokio::test]
async fn an_application_client_sends_the_requests() {
    let idp = idp().await;
    let client = reqwest::Client::new();
    let verifier = builder(&idp).http_client(client).build().unwrap();

    assert!(verifier.verify_token("opaque").await.is_ok());
}

#[rstest]
#[case::endpoint(
    IntrospectionTokenVerifier::builder("ftp://idp.example.com", "api", "s3cret"),
    "introspection_url \"ftp://idp.example.com\" is not an http or https URL"
)]
#[case::base_url(
    IntrospectionTokenVerifier::builder("https://idp.example.com", "api", "s3cret").base_url("api.example.com"),
    "base_url \"api.example.com\" is not an http or https URL"
)]
#[case::empty_audience(
    IntrospectionTokenVerifier::builder("https://idp.example.com", "api", "s3cret").audience(""),
    "audience must contain nonempty strings"
)]
fn configurations_that_cannot_work_are_refused(
    #[case] builder: IntrospectionTokenVerifierBuilder,
    #[case] message: &str,
) {
    assert_eq!(builder.build().unwrap_err().to_string(), message);
}

#[test]
fn the_client_secret_never_reaches_debug_output() {
    let builder = IntrospectionTokenVerifier::builder("https://idp.example.com", "api", "s3cret")
        .required_scopes(["read"])
        .base_url("https://api.example.com")
        .audience("https://api.example.com/mcp");
    let built = format!("{builder:?}");
    let verifier = builder.build().unwrap();

    let shown = format!("{built} {verifier:?}");

    assert!(
        shown.contains("api") && !shown.contains("s3cret"),
        "{shown}"
    );
    assert_eq!(
        (verifier.required_scopes(), verifier.resource_url("/mcp")),
        (
            vec!["read".to_owned()],
            Some("https://api.example.com/mcp".to_owned())
        )
    );
}

#[rstest]
#[case::default(None, 10)]
#[case::configured(Some(3), 3)]
#[tokio::test(start_paused = true)]
async fn an_endpoint_that_never_answers_times_out_whatever_the_client(
    #[case] timeout: Option<u64>,
    #[case] seconds: u64,
) {
    let idp = idp().await;
    idp.set_fault(Fault::Slow);
    let builder = builder(&idp).http_client(reqwest::Client::new());
    let builder = timeout
        .map(Duration::from_secs)
        .into_iter()
        .fold(builder, IntrospectionTokenVerifierBuilder::timeout);
    let verifier = builder.build().unwrap();
    let started = tokio::time::Instant::now();

    let refused = refusal(verifier.verify_token("opaque").await);

    let expected = format!("introspection failed: no answer within {seconds}s");
    assert_eq!((refused, started.elapsed().as_secs()), (expected, seconds));
}

#[tokio::test]
async fn the_longest_cache_ttl_caches() {
    let idp = idp().await;
    let verifier = builder(&idp).cache_ttl(Duration::MAX).build().unwrap();

    for _ in 0..2 {
        verifier.verify_token("opaque").await.unwrap();
    }

    assert_eq!(idp.requests(&idp.introspection_url()), 1);
}

#[tokio::test]
async fn an_endpoint_that_cannot_be_reached_refuses_the_token() {
    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let url = format!("http://{}/introspect", listener.local_addr().unwrap());
    drop(listener);
    let verifier = IntrospectionTokenVerifier::builder(url, "api", "s")
        .build()
        .unwrap();

    let refused = refusal(verifier.verify_token("opaque").await);

    assert!(refused.starts_with("introspection failed: "), "{refused}");
}
