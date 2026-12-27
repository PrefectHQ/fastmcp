//! `StaticTokenVerifier` and `DebugTokenVerifier`, the verifiers for tests
//! and development.

use fastmcp::auth::{AuthProvider, VerifyError};
use fastmcp_auth::{DebugTokenVerifier, StaticToken, StaticTokenVerifier};
use rstest::rstest;

fn refusal(result: Result<fastmcp::AccessToken, VerifyError>) -> String {
    match result {
        Err(VerifyError::Invalid(reason)) => reason,
        other => format!("not refused: {other:?}"),
    }
}

fn tokens() -> StaticTokenVerifier {
    StaticTokenVerifier::new([
        (
            "good",
            StaticToken::new("client-1", ["read", "write"])
                .subject("user-1")
                .expires_at(4_102_444_800),
        ),
        (
            "old",
            StaticToken::new("client-1", ["read"]).expires_at(946_684_800),
        ),
        ("narrow", StaticToken::new("client-1", ["write"])),
    ])
    .required_scopes(["read"])
}

#[tokio::test]
async fn a_known_token_verifies_as_configured() {
    let verified = tokens().verify_token("good").await.unwrap();

    assert_eq!(
        (
            verified.client_id.as_str(),
            verified.subject.as_deref(),
            verified.expires_at
        ),
        ("client-1", Some("user-1"), Some(4_102_444_800))
    );
}

#[rstest]
#[case::unknown("nope", "the token is not known")]
#[case::expired("old", "the token has expired")]
#[case::missing_scope("narrow", "the token lacks the required scope \"read\"")]
#[tokio::test]
async fn a_static_token_that_fails_a_check_is_refused(#[case] token: &str, #[case] reason: &str) {
    assert_eq!(refusal(tokens().verify_token(token).await), reason);
}

#[test]
fn the_static_verifier_never_shows_its_tokens() {
    let shown = format!("{:?}", tokens());

    assert_eq!(
        shown,
        r#"StaticTokenVerifier { tokens: 3, required_scopes: ["read"] }"#
    );
    assert_eq!(AuthProvider::required_scopes(&tokens()), ["read"]);
}

fn debug() -> DebugTokenVerifier {
    DebugTokenVerifier::default()
        .validate(|token| async move { token.starts_with("dev-") })
        .client_id("dev-client")
        .scopes(["notes:read"])
        .required_scopes(["notes:read"])
}

#[tokio::test]
async fn the_debug_verifier_accepts_what_its_function_accepts() {
    let verified = debug().verify_token("dev-1").await.unwrap();

    assert_eq!(
        (
            verified.client_id.as_str(),
            verified.scopes,
            verified.claims["token"].as_str()
        ),
        ("dev-client", vec!["notes:read".to_owned()], Some("dev-1"))
    );
}

#[rstest]
#[case::blank(DebugTokenVerifier::new(), " ", "the token is empty")]
#[case::not_validated(debug(), "prod-1", "the token did not validate")]
#[tokio::test]
async fn the_debug_verifier_refuses_blank_and_unvalidated_tokens(
    #[case] verifier: DebugTokenVerifier,
    #[case] token: &str,
    #[case] reason: &str,
) {
    assert_eq!(refusal(verifier.verify_token(token).await), reason);
}

#[tokio::test]
async fn without_a_function_the_debug_verifier_accepts_any_token() {
    let verified = DebugTokenVerifier::new()
        .verify_token("anything")
        .await
        .unwrap();

    assert_eq!(verified.client_id, "debug-client");
}

#[test]
fn the_debug_verifier_shows_its_configuration() {
    assert_eq!(
        format!("{:?}", debug()),
        r#"DebugTokenVerifier { client_id: "dev-client", scopes: ["notes:read"], required_scopes: ["notes:read"], .. }"#
    );
    assert_eq!(AuthProvider::required_scopes(&debug()), ["notes:read"]);
}
