//! `JwtVerifier` against a fake identity provider: configuration errors,
//! key rotation, the JWKS refresh rules, and failures of the key set.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::time::Duration;

use fastmcp::auth::{AuthProvider, VerifyError};
use fastmcp_auth::{
    Algorithm, JwtVerifier,
    testing::{FakeIdp, Fault, RsaKeyPair},
};
use rstest::rstest;
use serde_json::{Value, json};

/// The claims of a token the verifiers below accept.
fn claims(idp: &FakeIdp) -> Value {
    json!({
        "iss": idp.url(),
        "aud": "https://api.example.com/mcp",
        "sub": "user-1",
        "client_id": "client-1",
        "scope": "read write",
        "exp": 4_102_444_800_i64,
    })
}

fn verifier(idp: &FakeIdp) -> JwtVerifier {
    JwtVerifier::builder()
        .jwks_uri(idp.jwks_uri())
        .issuer(idp.url())
        .audience("https://api.example.com/mcp")
        .build()
        .unwrap()
}

/// A verifier that may fetch the key set for every unknown key ID.
fn eager(idp: &FakeIdp) -> JwtVerifier {
    JwtVerifier::builder()
        .jwks_uri(idp.jwks_uri())
        .jwks_refresh_interval(Duration::ZERO)
        .build()
        .unwrap()
}

/// The reason a verification was refused.
fn refusal(result: Result<fastmcp::AccessToken, VerifyError>) -> String {
    match result {
        Err(VerifyError::Invalid(reason)) => reason,
        other => format!("not refused: {other:?}"),
    }
}

const PEM: &str = "-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----\n";

#[rstest]
#[case::no_key(
    JwtVerifier::builder(),
    "either a public key or a JWKS URI must be provided"
)]
#[case::both(
    JwtVerifier::builder().public_key("k").jwks_uri("https://idp.example.com/jwks"),
    "provide either a public key or a JWKS URI, not both"
)]
#[case::secret_that_is_a_public_key(
    JwtVerifier::builder().algorithm(Algorithm::HS256).public_key(PEM),
    "symmetric HS* algorithms require a shared secret, not a public key"
)]
#[case::secret_from_a_key_set(
    JwtVerifier::builder().algorithm(Algorithm::HS256).jwks_uri("https://idp.example.com/jwks"),
    "symmetric HS* algorithms cannot be used with a JWKS URI; configure a shared secret with public_key instead"
)]
#[case::client_and_ssrf(
    JwtVerifier::builder()
        .jwks_uri("https://idp.example.com/jwks")
        .ssrf_safe(true)
        .http_client(reqwest::Client::new()),
    "an HTTP client cannot be used with SSRF protection, which needs its own hardened client"
)]
#[case::base_url(
    JwtVerifier::builder().public_key("k").base_url("ftp://api.example.com"),
    "base_url \"ftp://api.example.com\" is not an http or https URL"
)]
fn configurations_that_cannot_work_are_refused(
    #[case] builder: fastmcp_auth::JwtVerifierBuilder,
    #[case] message: &str,
) {
    assert_eq!(builder.build().unwrap_err().to_string(), message);
}

#[test]
fn a_key_that_does_not_parse_is_refused() {
    let error = JwtVerifier::builder()
        .public_key("not a key")
        .build()
        .unwrap_err();
    assert!(
        error
            .to_string()
            .starts_with("the public key for RS256 does not parse"),
        "{error}"
    );
}

#[tokio::test]
async fn a_token_signed_by_the_key_set_verifies() {
    let idp = FakeIdp::start().await.unwrap();
    let token = idp.token(&claims(&idp));

    let outcome = verifier(&idp).verify_token(&token).await.unwrap();

    assert_eq!(
        (
            outcome.client_id,
            outcome.scopes,
            outcome.subject,
            outcome.expires_at
        ),
        (
            "client-1".to_owned(),
            vec!["read".to_owned(), "write".to_owned()],
            Some("user-1".to_owned()),
            Some(4_102_444_800)
        )
    );
}

#[tokio::test]
async fn a_static_public_key_verifies_its_tokens() {
    let key = RsaKeyPair::generate("key-1");
    let verifier = JwtVerifier::builder()
        .public_key(key.public_key_pem())
        .build()
        .unwrap();

    let outcome = verifier
        .verify_token(&key.token(&json!({"sub": "user-1"})))
        .await
        .unwrap();

    assert_eq!(
        (outcome.client_id.as_str(), outcome.expires_at),
        ("user-1", None)
    );
}

#[rstest]
#[case::past_i64(1e20)]
#[case::far_past_i64(1e300)]
#[tokio::test]
async fn an_expiry_past_the_range_of_i64_never_expires(#[case] exp: f64) {
    let key = RsaKeyPair::generate("key-1");
    let verifier = JwtVerifier::builder()
        .public_key(key.public_key_pem())
        .build()
        .unwrap();

    let outcome = verifier
        .verify_token(&key.token(&json!({"exp": exp})))
        .await
        .unwrap();

    assert_eq!(outcome.expires_at, Some(i64::MAX));
}

#[rstest]
#[case::expired(json!({"exp": 946_684_800}), "the token has expired")]
#[case::not_yet_valid(json!({"nbf": 4_102_444_800_i64}), "the token is not valid yet")]
#[case::wrong_issuer(json!({"iss": "https://evil.example"}), "the issuer Some(String(\"https://evil.example\")) is not accepted")]
#[case::wrong_audience(json!({"aud": "https://evil.example"}), "the audience Some(String(\"https://evil.example\")) is not accepted")]
#[case::no_audience(json!({"aud": null}), "the audience Some(Null) is not accepted")]
#[tokio::test]
async fn claims_that_fail_a_check_are_refused(#[case] changes: Value, #[case] reason: &str) {
    let idp = FakeIdp::start().await.unwrap();
    let mut claims = claims(&idp);
    for (name, value) in changes.as_object().unwrap() {
        claims[name] = value.clone();
    }

    let result = verifier(&idp).verify_token(&idp.token(&claims)).await;

    assert_eq!(refusal(result), reason);
}

#[rstest]
#[case::none(json!({"alg": "none", "typ": "JWT"}), "the token's algorithm \"none\" is not RS256")]
#[case::hmac_with_the_public_key(json!({"alg": "HS256", "kid": "key-1"}), "the token's algorithm \"HS256\" is not RS256")]
#[case::no_algorithm(json!({"typ": "JWT"}), "the header has no alg")]
#[tokio::test]
async fn a_header_naming_another_algorithm_is_refused(#[case] header: Value, #[case] reason: &str) {
    let idp = FakeIdp::start().await.unwrap();
    let signed = idp.token(&claims(&idp));
    let (_, rest) = signed.split_once('.').unwrap();
    let encoded = base64_url(&header.to_string());
    let token = format!("{encoded}.{rest}");

    let result = verifier(&idp).verify_token(&token).await;

    assert_eq!(refusal(result), reason);
}

fn base64_url(text: &str) -> String {
    use base64::Engine;
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(text)
}

#[tokio::test]
async fn a_signature_from_another_key_is_refused() {
    let idp = FakeIdp::start().await.unwrap();
    let other = RsaKeyPair::generate("key-1");

    let result = verifier(&idp)
        .verify_token(&other.token(&claims(&idp)))
        .await;

    assert_eq!(refusal(result), "the signature does not verify");
}

#[tokio::test]
async fn a_rotated_key_is_fetched_when_a_token_names_it() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = eager(&idp);
    verifier
        .verify_token(&idp.token(&claims(&idp)))
        .await
        .unwrap();
    idp.rotate();

    let outcome = verifier.verify_token(&idp.token(&claims(&idp))).await;

    assert!(outcome.is_ok(), "{outcome:?}");
    assert_eq!(idp.requests(&idp.jwks_uri()), 2);
}

#[tokio::test]
async fn a_retired_key_stops_verifying_once_the_set_is_fetched_again() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = eager(&idp);
    let old = idp.token(&claims(&idp));
    idp.rotate();
    idp.retire();
    verifier
        .verify_token(&idp.token(&claims(&idp)))
        .await
        .unwrap();

    let result = verifier.verify_token(&old).await;

    assert_eq!(refusal(result), "key ID \"key-1\" not found in JWKS");
}

#[tokio::test]
async fn unknown_key_ids_fetch_at_most_once_per_interval() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = verifier(&idp);
    let stranger = RsaKeyPair::generate("unknown");

    let first = verifier.verify_token(&stranger.token(&claims(&idp))).await;
    let second = verifier.verify_token(&stranger.token(&claims(&idp))).await;

    assert_eq!(
        (
            refusal(first),
            refusal(second),
            idp.requests(&idp.jwks_uri())
        ),
        (
            "key ID \"unknown\" not found in JWKS".to_owned(),
            "no matching fresh JWKS key; refresh available shortly".to_owned(),
            1
        )
    );
}

#[tokio::test]
async fn a_zero_interval_fetches_for_every_unknown_key_id() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = eager(&idp);
    let stranger = RsaKeyPair::generate("unknown");

    for _ in 0..3 {
        drop(verifier.verify_token(&stranger.token(&claims(&idp))).await);
    }

    assert_eq!(idp.requests(&idp.jwks_uri()), 3);
}

#[rstest]
#[case::server_error(Fault::ServerError, "failed to fetch JWKS: HTTP 500 fetching ")]
#[case::not_json(Fault::MalformedJson, "invalid JWKS JSON: ")]
#[case::wrong_key_ids(Fault::WrongKeyId, "key ID \"key-1\" not found in JWKS")]
#[tokio::test]
async fn a_key_set_that_fails_refuses_the_token(#[case] fault: Fault, #[case] reason: &str) {
    let idp = FakeIdp::start().await.unwrap();
    idp.set_fault(fault);

    let result = verifier(&idp).verify_token(&idp.token(&claims(&idp))).await;

    let refused = refusal(result);
    assert!(refused.starts_with(reason), "{refused}");
}

#[tokio::test]
async fn a_key_set_that_never_answers_times_out() {
    let idp = FakeIdp::start().await.unwrap();
    idp.set_fault(Fault::Slow);
    let client = reqwest::Client::builder()
        .timeout(Duration::from_millis(50))
        .build()
        .unwrap();
    let verifier = JwtVerifier::builder()
        .jwks_uri(idp.jwks_uri())
        .http_client(client)
        .build()
        .unwrap();

    let result = verifier.verify_token(&idp.token(&claims(&idp))).await;

    assert!(refusal(result).starts_with("failed to fetch JWKS: "));
}

/// Waits until the key set has had `count` requests.
async fn requested(idp: &FakeIdp, count: usize) {
    let jwks = idp.jwks_uri();
    let waited = tokio::time::timeout(Duration::from_secs(10), async {
        while idp.requests(&jwks) < count {
            tokio::task::yield_now().await;
        }
    });
    waited.await.unwrap();
}

#[tokio::test(flavor = "multi_thread")]
async fn a_client_that_hangs_up_during_a_refresh_does_not_cancel_it() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = std::sync::Arc::new(verifier(&idp));
    let token = idp.token(&claims(&idp));
    idp.set_fault(Fault::Slow);
    let hung_up = tokio::spawn({
        let (verifier, token) = (verifier.clone(), token.clone());
        async move { verifier.verify_token(&token).await }
    });
    requested(&idp, 1).await;
    hung_up.abort();
    idp.set_fault(Fault::Healthy);

    let outcome = verifier.verify_token(&token).await;

    assert!(outcome.is_ok(), "{outcome:?}");
    assert_eq!(idp.requests(&idp.jwks_uri()), 1);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_cached_key_verifies_while_a_refresh_is_in_flight() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = std::sync::Arc::new(eager(&idp));
    let cached = idp.token(&claims(&idp));
    verifier.verify_token(&cached).await.unwrap();
    idp.rotate();
    idp.set_fault(Fault::Slow);
    let refreshing = tokio::spawn({
        let (verifier, rotated) = (verifier.clone(), idp.token(&claims(&idp)));
        async move { verifier.verify_token(&rotated).await }
    });
    requested(&idp, 2).await;

    let outcome =
        tokio::time::timeout(Duration::from_secs(10), verifier.verify_token(&cached)).await;

    idp.set_fault(Fault::Healthy);
    assert!(matches!(outcome, Ok(Ok(_))), "{outcome:?}");
    assert!(refreshing.await.unwrap().is_ok());
}

#[tokio::test]
async fn an_ssrf_safe_verifier_refuses_a_key_set_on_a_loopback_address() {
    let idp = FakeIdp::start().await.unwrap();
    let https = idp.jwks_uri().replace("http://", "https://");
    let verifier = JwtVerifier::builder()
        .jwks_uri(https)
        .ssrf_safe(true)
        .build()
        .unwrap();

    let result = verifier.verify_token(&idp.token(&claims(&idp))).await;

    let refused = refusal(result);
    assert!(refused.starts_with("failed to fetch JWKS: "), "{refused}");
    assert_eq!(idp.requests(&idp.jwks_uri()), 0);
}

#[test]
fn the_verifier_names_its_scopes_and_resource() {
    let verifier = JwtVerifier::builder()
        .public_key("secret")
        .algorithm(Algorithm::HS256)
        .required_scopes(["read"])
        .base_url("https://api.example.com")
        .build()
        .unwrap();

    assert_eq!(
        (verifier.required_scopes(), verifier.resource_url("/mcp")),
        (
            vec!["read".to_owned()],
            Some("https://api.example.com/mcp".to_owned())
        )
    );
}

#[test]
fn a_resource_base_url_takes_the_place_of_the_base_url() {
    let verifier = JwtVerifier::builder()
        .public_key("secret")
        .algorithm(Algorithm::HS256)
        .base_url("https://internal.example.com")
        .resource_base_url("https://api.example.com/v1")
        .build()
        .unwrap();

    assert_eq!(
        verifier.resource_url("/mcp").as_deref(),
        Some("https://api.example.com/v1/mcp")
    );
}

#[tokio::test]
async fn a_token_longer_than_any_header_payload_and_signature_is_refused() {
    let idp = FakeIdp::start().await.unwrap();

    let result = verifier(&idp).verify_token(&"a".repeat(130_000)).await;

    assert_eq!(refusal(result), "the token is too long");
}

/// Serves `body` as a key set, and returns its URL.
async fn key_set(body: String) -> String {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/jwks", listener.local_addr().unwrap());
    let app = axum::Router::new().route("/jwks", axum::routing::get(move || async move { body }));
    tokio::spawn(axum::serve(listener, app).into_future());
    url
}

/// The reason a token from `key` is refused by a verifier of the key set
/// that holds `jwk`, or an empty string when it verifies.
async fn verify_with(key: &RsaKeyPair, jwk: Value) -> String {
    let uri = key_set(json!({"keys": [jwk]}).to_string()).await;
    let verifier = JwtVerifier::builder().jwks_uri(uri).build().unwrap();
    match verifier
        .verify_token(&key.token(&json!({"sub": "user-1"})))
        .await
    {
        Ok(_) => String::new(),
        Err(error) => error.to_string(),
    }
}

const UNUSABLE: &str =
    "invalid token: key ID \"key-1\" found in JWKS but its key type is unsupported";

#[rstest]
#[case::certificate_chain("x5c", json!(["MIIB"]), "")]
#[case::certificate_chain_that_is_not_a_list("x5c", json!("MIIB"), UNUSABLE)]
#[case::signing_use_as_a_list("use", json!(["sig"]), UNUSABLE)]
#[tokio::test]
async fn a_key_python_skips_is_skipped(
    #[case] name: &str,
    #[case] value: Value,
    #[case] reason: &str,
) {
    let key = RsaKeyPair::generate("key-1");
    let mut jwk = key.jwk();
    jwk[name] = value;
    jwk["key_ops"] = json!(["verify"]);

    assert_eq!(verify_with(&key, jwk).await, reason);
}

#[tokio::test]
async fn a_key_set_over_a_mebibyte_is_refused() {
    let uri = key_set("x".repeat((1 << 20) + 1)).await;
    let verifier = JwtVerifier::builder()
        .jwks_uri(uri.clone())
        .build()
        .unwrap();
    let key = RsaKeyPair::generate("key-1");

    let result = verifier
        .verify_token(&key.token(&json!({"sub": "user-1"})))
        .await;

    assert_eq!(
        refusal(result),
        format!("failed to fetch JWKS: the JWKS at {uri} is larger than 1048576 bytes")
    );
}

#[rstest]
#[case::header("!!.e30.AA", "the header does not decode: ")]
#[case::payload("eyJhbGciOiJSUzI1NiJ9.!!.AA", "the payload does not decode: ")]
#[tokio::test]
async fn a_part_that_is_not_base64url_is_refused(#[case] token: &str, #[case] reason: &str) {
    let idp = FakeIdp::start().await.unwrap();

    let refused = refusal(verifier(&idp).verify_token(token).await);

    assert!(refused.starts_with(reason), "{refused}");
}

/// A token that names `kid` and carries no valid signature: the key is
/// looked up before the signature is checked, so anyone can send one.
fn forged(kid: &str) -> String {
    let header = base64_url(&json!({"alg": "RS256", "kid": kid}).to_string());
    format!("{header}.e30.AAAA")
}

#[tokio::test(flavor = "multi_thread")]
async fn tokens_that_hang_up_during_a_refresh_leave_no_task_behind() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = verifier(&idp);
    idp.set_fault(Fault::Slow);
    let before = crate::tasks();

    for i in 0..1000 {
        assert!(crate::hang_up(
            verifier.verify_token(&forged(&format!("k{i}")))
        ));
    }
    requested(&idp, 1).await;
    let during = crate::tasks();

    idp.set_fault(Fault::Healthy);
    assert!(
        during < before + 10,
        "{before} tasks before, {during} during"
    );
    assert_eq!(idp.requests(&idp.jwks_uri()), 1);
}

#[tokio::test(flavor = "multi_thread")]
async fn tokens_that_wait_for_one_refresh_share_its_result() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = std::sync::Arc::new(verifier(&idp));
    idp.set_fault(Fault::Slow);
    let waiting: Vec<_> = (0..3)
        .map(|_| {
            let (verifier, token) = (verifier.clone(), idp.token(&claims(&idp)));
            tokio::spawn(async move { verifier.verify_token(&token).await })
        })
        .collect();
    requested(&idp, 1).await;
    idp.set_fault(Fault::Healthy);

    for outcome in waiting {
        assert!(outcome.await.unwrap().is_ok());
    }
    assert_eq!(idp.requests(&idp.jwks_uri()), 1);
}

/// A verifier whose key set is fetched with a client that has no timeout
/// of its own, as `reqwest::Client::new()` is.
fn without_a_client_timeout(idp: &FakeIdp) -> fastmcp_auth::JwtVerifierBuilder {
    JwtVerifier::builder()
        .jwks_uri(idp.jwks_uri())
        .http_client(reqwest::Client::new())
}

fn with_a_two_second_timeout(idp: &FakeIdp) -> fastmcp_auth::JwtVerifierBuilder {
    without_a_client_timeout(idp).timeout(Duration::from_secs(2))
}

#[rstest]
#[case::default(without_a_client_timeout, 10)]
#[case::configured(with_a_two_second_timeout, 2)]
#[tokio::test(start_paused = true)]
async fn a_key_set_that_never_answers_times_out_whatever_the_client(
    #[case] builder: fn(&FakeIdp) -> fastmcp_auth::JwtVerifierBuilder,
    #[case] seconds: u64,
) {
    let idp = FakeIdp::start().await.unwrap();
    idp.set_fault(Fault::Slow);
    let verifier = builder(&idp).build().unwrap();
    let started = tokio::time::Instant::now();

    let refused = refusal(verifier.verify_token(&idp.token(&claims(&idp))).await);

    let expected = format!(
        "failed to fetch JWKS: no answer within {seconds}s fetching {}",
        idp.jwks_uri()
    );
    assert_eq!((refused, started.elapsed().as_secs()), (expected, seconds));
}

#[rstest]
#[case::colon("https://api.example.com/:tenant")]
#[case::star("https://api.example.com/*/v1")]
fn a_base_url_the_router_cannot_serve_is_refused(#[case] base_url: &str) {
    let error = JwtVerifier::builder()
        .public_key("k")
        .base_url(base_url)
        .build()
        .unwrap_err();

    assert_eq!(
        error.to_string(),
        format!(
            "base_url {base_url:?} has a path segment that starts with : or *, which the HTTP router cannot serve"
        )
    );
}
