use super::{AuthProvider, Idp, OAuthProfile, StatusCode, rstest};
use fastmcp::auth::VerifyError;

#[rstest]
#[case::invalid(StatusCode::UNAUTHORIZED)]
#[case::redirect(StatusCode::FOUND)]
#[case::forbidden(StatusCode::FORBIDDEN)]
#[tokio::test]
async fn a_refusal_invalidates_the_token(#[case] status: StatusCode) {
    let idp = Idp::start(status, "").await;
    let result = idp
        .verifier(OAuthProfile::github())
        .verify_token("fixture")
        .await;
    assert!(matches!(result, Err(VerifyError::Invalid(_))));
}

#[rstest]
#[case::rate(StatusCode::TOO_MANY_REQUESTS, "")]
#[case::server(StatusCode::SERVICE_UNAVAILABLE, "")]
#[case::invalid(StatusCode::OK, "[1,2]")]
#[case::no_id(StatusCode::OK, "{}")]
#[case::secondary(StatusCode::FORBIDDEN, r#"{"message":"secondary rate limit"}"#)]
#[tokio::test]
async fn transient_or_incomplete_answers_leave_the_token_undecided(
    #[case] status: StatusCode,
    #[case] body: &'static str,
) {
    let idp = Idp::start((status, body), "").await;
    assert!(matches!(
        idp.verifier(OAuthProfile::github())
            .verify_token("fixture")
            .await,
        Err(VerifyError::Unavailable(_))
    ));
}

#[rstest]
#[case::quota("X-RateLimit-Remaining", "0")]
#[case::retry("Retry-After", "5")]
#[tokio::test]
async fn github_scope_rate_limits_are_temporary(
    #[case] name: &'static str,
    #[case] value: &'static str,
) {
    let idp = Idp::start(r#"{"id":42}"#, (StatusCode::FORBIDDEN, [(name, value)], "")).await;
    assert!(matches!(
        idp.verifier(OAuthProfile::github())
            .verify_token("fixture")
            .await,
        Err(VerifyError::Unavailable(_))
    ));
}

#[tokio::test]
async fn a_large_response_is_unavailable() {
    let idp = Idp::start("a".repeat((1 << 20) + 1), "").await;
    assert!(matches!(
        idp.verifier(OAuthProfile::google())
            .verify_token("fixture")
            .await,
        Err(VerifyError::Unavailable(_))
    ));
}

#[tokio::test]
async fn hugging_face_propagates_an_outage_at_whoami() {
    let idp = Idp::start(r#"{"sub":"42"}"#, StatusCode::BAD_GATEWAY).await;
    assert!(matches!(
        idp.verifier(OAuthProfile::hugging_face())
            .verify_token("fixture")
            .await,
        Err(VerifyError::Unavailable(_))
    ));
}

#[tokio::test]
async fn inability_to_contact_the_issuer_is_not_a_token_refusal() {
    use std::time::Duration;
    let verifier = OAuthProfile::github()
        .verification_endpoints("", "")
        .timeout(Duration::from_secs(1))
        .token_verifier("", None)
        .unwrap();
    assert!(matches!(
        verifier.verify_token("fixture").await,
        Err(VerifyError::Unavailable(_))
    ));
}

#[tokio::test]
async fn hugging_face_needs_a_subject() {
    let idp = Idp::start("{}", "{}").await;
    assert!(matches!(
        idp.verifier(OAuthProfile::hugging_face())
            .verify_token("fixture")
            .await,
        Err(VerifyError::Invalid(_))
    ));
}

#[rstest]
#[case(r#"{"application":{"id":"app"},"scopes":23}"#)]
#[case(r#"{"application":{"id":"app"},"user":42}"#)]
#[tokio::test]
async fn discord_malformed_responses_are_unavailable(#[case] body: &'static str) {
    let idp = Idp::start(body, "").await;
    assert!(matches!(
        idp.verifier(OAuthProfile::discord())
            .verify_token("fixture")
            .await,
        Err(VerifyError::Unavailable(_))
    ));
}
