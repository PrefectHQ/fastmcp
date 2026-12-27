//! What a context leaves out when it prints a credential.
//!
//! A snapshot and an access token carry the caller's credentials, because
//! a handler that acts for the caller needs them.  Their `Debug` output goes
//! to logs, so it replaces what looks like a credential.  Serializing
//! keeps everything, which is how a snapshot is stored.

use serde_json::Value;

/// Printed in place of a credential.
pub(super) const REDACTED: &str = "<redacted>";

/// Parts of a header's name that mark its value as a credential, such as
/// `x-api-key`, written with `-` for every separator.
const CREDENTIAL_WORDS: &[&str] = &[
    "api-key",
    "apikey",
    "subscription-key",
    "functions-key",
    "dpop",
    "token",
    "secret",
    "password",
    "session",
    "auth",
    "cookie",
    "credential",
];

/// Whether the header named `name` holds a credential.  `_` counts as `-`,
/// since some clients write `x-api_key`.
pub(super) fn is_credential_header(name: &str) -> bool {
    let name = name.to_ascii_lowercase().replace('_', "-");
    CREDENTIAL_WORDS.iter().any(|word| name.contains(word))
}

/// Claim names that hold a credential whatever their value is.
const SECRET_CLAIMS: &[&str] = &[
    "token",
    "access_token",
    "refresh_token",
    "id_token",
    "client_secret",
];

/// `claims` with every credential replaced: a claim named like one, and any
/// string, at any depth, that contains the bearer `token`.  A verifier may
/// keep the bearer token among the claims, as a debug verifier does.
pub(super) fn claims(claims: &crate::protocol::JsonObject, token: &str) -> Value {
    let redacted = claims.iter().map(|(name, value)| {
        let secret = SECRET_CLAIMS.contains(&name.as_str());
        let value = if secret {
            Value::from(REDACTED)
        } else {
            without_token(value, token)
        };
        (name.clone(), value)
    });
    Value::Object(redacted.collect())
}

fn without_token(value: &Value, token: &str) -> Value {
    match value {
        Value::String(text) if !token.is_empty() && text.contains(token) => Value::from(REDACTED),
        Value::Array(items) => {
            Value::Array(items.iter().map(|v| without_token(v, token)).collect())
        }
        Value::Object(object) => claims(object, token),
        other => other.clone(),
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::json;

    use super::{claims, is_credential_header};

    #[rstest]
    #[case("Authorization", true)]
    #[case("cookie", true)]
    #[case("X-Api-Key", true)]
    #[case("x-amz-security-token", true)]
    #[case("x-session-id", true)]
    #[case("Ocp-Apim-Subscription-Key", true)]
    #[case("x-functions-key", true)]
    #[case("dpop", true)]
    #[case("x-api_key", true)]
    #[case("x_auth_token", true)]
    #[case("x-tenant", false)]
    #[case("user-agent", false)]
    fn headers_named_like_credentials_are_credentials(#[case] name: &str, #[case] expected: bool) {
        assert_eq!(is_credential_header(name), expected);
    }

    #[test]
    fn claims_hide_the_token_wherever_it_hides() {
        let object = json!({
            "token": "other",
            "sub": "alice",
            "nested": { "copy": "Bearer SECRET-1", "list": ["x", "SECRET-1"] },
        });

        let redacted = claims(object.as_object().unwrap(), "SECRET-1");

        assert_eq!(
            redacted,
            json!({
                "token": "<redacted>",
                "sub": "alice",
                "nested": { "copy": "<redacted>", "list": ["x", "<redacted>"] },
            })
        );
    }

    #[test]
    fn an_empty_token_hides_nothing_by_value() {
        let object = json!({ "sub": "alice" });

        assert_eq!(claims(object.as_object().unwrap(), ""), object);
    }
}
