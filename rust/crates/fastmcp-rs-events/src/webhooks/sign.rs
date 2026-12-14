//! Signing and checking deliveries, as Standard Webhooks defines them:
//! every POST carries `webhook-id`, `webhook-timestamp`, and
//! `webhook-signature` headers, signed with the `whsec_` secret the client
//! chose when it subscribed.

use std::time::{Duration, SystemTime};

use base64::{
    Engine as _, alphabet,
    engine::general_purpose::{GeneralPurpose, GeneralPurposeConfig},
    prelude::BASE64_STANDARD,
};
use fastmcp::http::HeaderMap;
use hmac::{Hmac, KeyInit as _, Mac as _};
use serde_json::{Map, Value};
use sha2::Sha256;
use subtle::ConstantTimeEq as _;

/// The prefix of every webhook signing secret.
pub const SECRET_PREFIX: &str = "whsec_";
/// The header that names the subscription a delivery belongs to.
pub const SUBSCRIPTION_ID_HEADER: &str = "X-MCP-Subscription-Id";
/// The header with the delivery's message ID, the same on every retry.
pub const WEBHOOK_ID_HEADER: &str = "webhook-id";
/// The header with when the delivery was signed, in seconds since the epoch.
pub const WEBHOOK_TIMESTAMP_HEADER: &str = "webhook-timestamp";
/// The header with the delivery's `v1,` signatures.
pub const WEBHOOK_SIGNATURE_HEADER: &str = "webhook-signature";
/// How far a delivery's timestamp may be from now before
/// [`verify_webhook`] refuses it, as Standard Webhooks recommends.
pub const TIMESTAMP_TOLERANCE: Duration = Duration::from_secs(300);

/// Why [`verify_webhook`] refused a delivery.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[non_exhaustive]
pub enum WebhookVerificationError {
    /// A Standard Webhooks header is missing.
    #[error("Missing Standard Webhooks headers")]
    MissingHeaders,
    /// The `webhook-timestamp` header is not a whole number of seconds.
    #[error("Invalid webhook-timestamp")]
    InvalidTimestamp,
    /// The delivery was signed longer ago, or further ahead, than the
    /// tolerance.
    #[error("Delivery timestamp is outside the tolerance")]
    Expired,
    /// No signature matches any of the secrets.
    #[error("No signature matches")]
    NoMatch,
    /// The signature matches, but the body is not a JSON object.
    #[error("The body is not a JSON object")]
    Body,
}

/// A fresh signing secret for `events/subscribe`: `whsec_` and 32 random
/// bytes in base64.
pub fn new_webhook_secret() -> String {
    let key: [u8; 32] = rand::random();
    format!("{SECRET_PREFIX}{}", BASE64_STANDARD.encode(key))
}

/// The key a `whsec_` secret encodes, or what is wrong with it in Python's
/// words, which `events/subscribe` sends the client.
pub(crate) fn secret_bytes(secret: &str) -> Result<Vec<u8>, &'static str> {
    // Python's b64decode accepts non-zero trailing bits in a padded secret.
    const PYTHON_BASE64: GeneralPurpose = GeneralPurpose::new(
        &alphabet::STANDARD,
        GeneralPurposeConfig::new().with_decode_allow_trailing_bits(true),
    );
    let encoded = secret
        .strip_prefix(SECRET_PREFIX)
        .ok_or("A webhook secret starts with whsec_")?;
    let key = PYTHON_BASE64
        .decode(encoded)
        .map_err(|_| "A webhook secret is whsec_ followed by base64")?;
    if !(24..=64).contains(&key.len()) {
        return Err("A webhook secret encodes 24 to 64 bytes");
    }
    Ok(key)
}

/// The `v1,` signature of one delivery.
pub(crate) fn sign(key: &[u8], message_id: &str, timestamp: i64, body: &[u8]) -> String {
    #[expect(clippy::expect_used, reason = "HMAC takes a key of any length")]
    let mut mac = Hmac::<Sha256>::new_from_slice(key).expect("HMAC accepts any key length");
    mac.update(format!("{message_id}.{timestamp}.").as_bytes());
    mac.update(body);
    format!("v1,{}", BASE64_STANDARD.encode(mac.finalize().into_bytes()))
}

/// Checks a delivery's signature and age, then parses its body, as
/// Python's `verify_webhook` does.  Pass the raw body exactly as received.
/// `secrets` holds the subscription's secret, or several while one is
/// being rotated; a secret that is not a valid `whsec_` secret matches
/// nothing.  A body with a `type` member is a control message (`gap`,
/// `terminated`, or `verification`); any other body is one event.
///
/// # Errors
///
/// A [`WebhookVerificationError`] when a header is missing, the timestamp
/// is not a number or is further than `tolerance` from now, no signature
/// matches, or the body is not a JSON object.
pub fn verify_webhook(
    secrets: &[&str],
    headers: &HeaderMap,
    body: &[u8],
    tolerance: Duration,
) -> Result<Map<String, Value>, WebhookVerificationError> {
    verify_at(secrets, headers, body, tolerance, SystemTime::now())
}

fn verify_at(
    secrets: &[&str],
    headers: &HeaderMap,
    body: &[u8],
    tolerance: Duration,
    now: SystemTime,
) -> Result<Map<String, Value>, WebhookVerificationError> {
    let header = |name: &str| {
        let value = headers.get(name).and_then(|value| value.to_str().ok());
        value.filter(|value| !value.is_empty())
    };
    let (Some(message_id), Some(timestamp), Some(signatures)) = (
        header(WEBHOOK_ID_HEADER),
        header(WEBHOOK_TIMESTAMP_HEADER),
        header(WEBHOOK_SIGNATURE_HEADER),
    ) else {
        return Err(WebhookVerificationError::MissingHeaders);
    };
    let sent: i64 = timestamp
        .parse()
        .map_err(|_| WebhookVerificationError::InvalidTimestamp)?;
    let now = now
        .duration_since(SystemTime::UNIX_EPOCH)
        .map_or(0, |since| since.as_secs());
    // In i128, where neither the difference nor its size can overflow, as
    // Python's integers cannot: a timestamp near the ends of i64 would wrap
    // past the tolerance in i64.
    let age = i128::from(now) - i128::from(sent);
    if age.unsigned_abs() > u128::from(tolerance.as_secs()) {
        return Err(WebhookVerificationError::Expired);
    }
    let keys = secrets
        .iter()
        .filter_map(|secret| secret_bytes(secret).ok());
    for key in keys {
        let expected = sign(&key, message_id, sent, body);
        let matched = signatures
            .split_whitespace()
            .any(|given| constant_time_eq(expected.as_bytes(), given.as_bytes()));
        if matched {
            return serde_json::from_slice(body).map_err(|_| WebhookVerificationError::Body);
        }
    }
    Err(WebhookVerificationError::NoMatch)
}

/// Whether `a` and `b` are equal, in time that does not depend on where
/// they differ, so a forger learns nothing from how long a refusal takes.
pub(crate) fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    a.ct_eq(b).into()
}

#[cfg(test)]
mod tests;
