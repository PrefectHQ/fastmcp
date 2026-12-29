use std::time::{Duration, SystemTime, UNIX_EPOCH};

use fastmcp::http::{HeaderMap, HeaderValue};
use rstest::rstest;
use serde_json::json;

use super::{
    TIMESTAMP_TOLERANCE, WebhookVerificationError, new_webhook_secret, secret_bytes, sign,
    verify_at, verify_webhook,
};
use crate::webhooks::canonical::tests::vectors;

const SECRET: &str = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw";

fn headers(id: &str, timestamp: &str, signature: &str) -> HeaderMap {
    let mut headers = HeaderMap::new();
    for (name, value) in [
        ("webhook-id", id),
        ("webhook-timestamp", timestamp),
        ("webhook-signature", signature),
    ] {
        if !value.is_empty() {
            headers.insert(name, HeaderValue::from_str(value).unwrap());
        }
    }
    headers
}

fn at(seconds: u64) -> SystemTime {
    UNIX_EPOCH + Duration::from_secs(seconds)
}

#[test]
fn signatures_match_python() {
    for v in vectors().signatures {
        let key = secret_bytes(&v.secret).unwrap();
        assert_eq!(
            sign(&key, &v.id, v.timestamp, v.body.as_bytes()),
            v.signature,
            "{}",
            v.id
        );
    }
}

#[test]
fn python_signatures_verify() {
    let v = &vectors().signatures[1];
    let headers = headers(&v.id, &v.timestamp.to_string(), &v.signature);
    let now = at(v.timestamp.unsigned_abs());
    let body = verify_at(
        &[&v.secret],
        &headers,
        v.body.as_bytes(),
        TIMESTAMP_TOLERANCE,
        now,
    );
    assert_eq!(body.unwrap()["challenge"], json!("abc"));
}

#[rstest]
#[case::no_prefix(
    "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw",
    "A webhook secret starts with whsec_"
)]
#[case::not_base64("whsec_not base64!", "A webhook secret is whsec_ followed by base64")]
#[case::line_break(
    "whsec_MfKQ9r8GKYqrTwjU\nPD8ILPZIo2LaLaSw",
    "A webhook secret is whsec_ followed by base64"
)]
#[case::too_short("whsec_YWJj", "A webhook secret encodes 24 to 64 bytes")]
fn bad_secrets_are_refused_in_pythons_words(#[case] secret: &str, #[case] message: &str) {
    assert_eq!(secret_bytes(secret), Err(message));
}

#[test]
fn a_new_secret_is_32_bytes() {
    let secret = new_webhook_secret();
    assert_eq!(secret_bytes(&secret).unwrap().len(), 32);
}

const SENT: u64 = 1_765_400_000;

/// A signed delivery sent at `SENT` with body `{}`, checked at `now`
/// against `secrets`.
fn check(
    secrets: &[&str],
    timestamp: &str,
    signature: &str,
    now: SystemTime,
) -> Result<(), WebhookVerificationError> {
    let headers = headers("msg_1", timestamp, signature);
    verify_at(secrets, &headers, b"{}", TIMESTAMP_TOLERANCE, now).map(drop)
}

fn signed() -> String {
    let key = secret_bytes(SECRET).unwrap();
    sign(&key, "msg_1", i64::try_from(SENT).unwrap(), b"{}")
}

#[rstest]
#[case::now(SENT)]
#[case::at_the_tolerance_after(SENT + 300)]
#[case::at_the_tolerance_before(SENT - 300)]
fn a_delivery_within_the_tolerance_verifies(#[case] now: u64) {
    assert_eq!(
        check(&[SECRET], &SENT.to_string(), &signed(), at(now)),
        Ok(())
    );
}

#[rstest]
#[case::too_old(SENT + 301)]
#[case::too_new(SENT - 301)]
fn a_delivery_outside_the_tolerance_is_refused(#[case] now: u64) {
    let checked = check(&[SECRET], &SENT.to_string(), &signed(), at(now));
    assert_eq!(checked, Err(WebhookVerificationError::Expired));
}

/// Go's check subtracted, so `now - 2^63` wrapped to within the tolerance.
#[rstest]
#[case::min(i64::MIN)]
#[case::now_less_two_to_the_63(i64::try_from(SENT).unwrap().wrapping_sub(i64::MAX).wrapping_sub(1))]
#[case::max(i64::MAX)]
fn a_timestamp_near_the_ends_of_i64_is_refused(#[case] timestamp: i64) {
    let key = secret_bytes(SECRET).unwrap();
    let signature = sign(&key, "msg_1", timestamp, b"{}");
    let checked = check(&[SECRET], &timestamp.to_string(), &signature, at(SENT));
    assert_eq!(checked, Err(WebhookVerificationError::Expired));
}

#[rstest]
#[case::no_id("", "1", "v1,x")]
#[case::no_timestamp("msg_1", "", "v1,x")]
#[case::no_signature("msg_1", "1", "")]
fn missing_headers_are_refused(#[case] id: &str, #[case] timestamp: &str, #[case] signature: &str) {
    let checked = verify_at(
        &[SECRET],
        &headers(id, timestamp, signature),
        b"{}",
        TIMESTAMP_TOLERANCE,
        at(SENT),
    );
    assert_eq!(checked, Err(WebhookVerificationError::MissingHeaders));
}

#[test]
fn a_timestamp_that_is_not_a_number_is_refused() {
    let checked = check(&[SECRET], "soon", &signed(), at(SENT));
    assert_eq!(checked, Err(WebhookVerificationError::InvalidTimestamp));
}

#[rstest]
#[case::wrong_signature(&[SECRET], "v1,AAAA")]
#[case::other_secret(&["whsec_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"], "")]
#[case::invalid_secret(&["not a secret"], "")]
#[case::no_secrets(&[], "")]
fn a_signature_no_secret_matches_is_refused(#[case] secrets: &[&str], #[case] signature: &str) {
    let signature = if signature.is_empty() {
        signed()
    } else {
        signature.to_owned()
    };
    let checked = check(secrets, &SENT.to_string(), &signature, at(SENT));
    assert_eq!(checked, Err(WebhookVerificationError::NoMatch));
}

#[rstest]
#[case::second_of_two_signatures(&[SECRET], true)]
#[case::second_of_two_secrets(&["whsec_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", SECRET], false)]
fn any_signature_and_any_secret_may_match(#[case] secrets: &[&str], #[case] two_signatures: bool) {
    let signature = if two_signatures {
        format!("v1,AAAA {}", signed())
    } else {
        signed()
    };
    assert_eq!(
        check(secrets, &SENT.to_string(), &signature, at(SENT)),
        Ok(())
    );
}

#[test]
fn a_body_that_is_not_an_object_is_refused() {
    let key = secret_bytes(SECRET).unwrap();
    let signature = sign(&key, "msg_1", i64::try_from(SENT).unwrap(), b"[1]");
    let headers = headers("msg_1", &SENT.to_string(), &signature);
    let checked = verify_at(&[SECRET], &headers, b"[1]", TIMESTAMP_TOLERANCE, at(SENT));
    assert_eq!(checked, Err(WebhookVerificationError::Body));
}

#[test]
fn verify_webhook_checks_against_the_system_clock() {
    let checked = verify_webhook(
        &[SECRET],
        &headers("msg_1", &SENT.to_string(), &signed()),
        b"{}",
        TIMESTAMP_TOLERANCE,
    );
    assert_eq!(checked, Err(WebhookVerificationError::Expired));
}
