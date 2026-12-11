//! Client authentication at the token and revocation endpoints: the MCP
//! SDK's `ClientAuthenticator` (`client_secret_basic`,
//! `client_secret_post`, and `none`), and Python `FastMCP`'s
//! `PrivateKeyJWTClientAuthenticator`, which adds RFC 7523
//! `private_key_jwt` for clients from a client ID metadata document.

use crate::{
    ClientInfo, ProviderError, cimd::CimdClientManager, handlers::form::Form,
    provider::OAuthProvider, server::Shared,
};
use axum::http::{HeaderMap, HeaderValue, header};
use base64::Engine as _;

/// The `client_assertion_type` of RFC 7523 section 2.2.
const JWT_BEARER_ASSERTION_TYPE: &str = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer";

/// Why a client did not authenticate.
#[derive(Debug)]
pub(crate) enum AuthFailure {
    /// The credentials are missing or wrong; the message is the SDK's.
    Refused(String),
    /// The provider failed to look the client up.
    Failed(ProviderError),
}

fn refuse<T>(message: impl Into<String>) -> Result<T, AuthFailure> {
    Err(AuthFailure::Refused(message.into()))
}

/// The client that a token or revocation request authenticates as.
///
/// With a client ID metadata document manager, a request without a
/// `client_id` that carries a JWT bearer `client_assertion` names its
/// client in the assertion's `sub`, as RFC 7523 allows; the client ID is
/// then added to `form`, where the token request reads it.
///
/// Only the client lookup depends on `P`; the checks around it are
/// functions compiled once.
pub(crate) async fn authenticate<P: OAuthProvider>(
    shared: &Shared<P>,
    form: &mut Form,
    headers: &HeaderMap,
) -> Result<ClientInfo, AuthFailure> {
    let cimd = shared.config.cimd.as_ref();
    let (client_id, inferred) = requested_client(form, cimd)?;
    let client = shared
        .client(&client_id)
        .await
        .map_err(AuthFailure::Failed)?;
    let client = client.ok_or_else(|| AuthFailure::Refused("Invalid client_id".to_owned()))?;
    let endpoint = shared.config.endpoint("/token");
    let presented = Presented {
        client_id,
        inferred,
        endpoint,
    };
    verify(cimd, client, presented, form, headers).await
}

/// The client ID a request names, and whether it came from the `sub` of
/// its assertion rather than its `client_id`.
fn requested_client(
    form: &Form,
    cimd: Option<&CimdClientManager>,
) -> Result<(String, bool), AuthFailure> {
    let client_id = form.text("client_id").filter(|id| !id.is_empty());
    if let Some(client_id) = client_id {
        return Ok((client_id.to_owned(), false));
    }
    if cimd.is_none() || form.text("client_assertion_type") != Some(JWT_BEARER_ASSERTION_TYPE) {
        return refuse("Missing client_id");
    }
    let Some(assertion) = form.text("client_assertion").filter(|a| !a.is_empty()) else {
        return refuse("Missing client_assertion");
    };
    Ok((assertion_subject(assertion)?, true))
}

/// How a request named its client, and the token endpoint an assertion
/// must name.
struct Presented {
    client_id: String,
    inferred: bool,
    endpoint: String,
}

/// `client`, when the request's credentials are good for it: a
/// `private_key_jwt` assertion for a client from a document, and otherwise
/// the SDK's secret checks.
async fn verify(
    cimd: Option<&CimdClientManager>,
    client: ClientInfo,
    presented: Presented,
    form: &mut Form,
    headers: &HeaderMap,
) -> Result<ClientInfo, AuthFailure> {
    let method = client.token_endpoint_auth_method.as_deref();
    if let (Some(cimd), Some("private_key_jwt")) = (cimd, method) {
        if form.text("client_assertion_type") != Some(JWT_BEARER_ASSERTION_TYPE) {
            return refuse(format!(
                "Invalid client_assertion_type: expected {JWT_BEARER_ASSERTION_TYPE}"
            ));
        }
        let Some(assertion) = form.text("client_assertion").filter(|a| !a.is_empty()) else {
            return refuse("Missing client_assertion");
        };
        if let Err(reason) = cimd
            .validate_private_key_jwt(assertion, &client, &presented.endpoint)
            .await
        {
            return refuse(format!("Invalid client assertion: {reason}"));
        }
        if presented.inferred {
            form.push("client_id", presented.client_id);
        }
        return Ok(client);
    }
    if presented.inferred {
        return refuse("Client does not use private_key_jwt");
    }
    check_secret(&client, &presented.client_id, form, headers)?;
    Ok(client)
}

/// The client ID in the `sub` of an unverified assertion, which only picks
/// the client whose keys then verify it.
fn assertion_subject(assertion: &str) -> Result<String, AuthFailure> {
    let mut segments = assertion.split('.');
    let decode = |segment: Option<&str>| -> Option<serde_json::Value> {
        let bytes = base64::engine::general_purpose::URL_SAFE_NO_PAD
            .decode(segment?.trim_end_matches('='))
            .ok()?;
        serde_json::from_slice(&bytes).ok()
    };
    let header = decode(segments.next());
    let claims = decode(segments.next());
    let (Some(serde_json::Value::Object(_)), Some(claims)) = (header, claims) else {
        return refuse("Invalid client assertion");
    };
    match claims.get("sub") {
        Some(serde_json::Value::String(sub)) if !sub.is_empty() => Ok(sub.clone()),
        _ => refuse("Missing client assertion subject"),
    }
}

/// The SDK's checks of a client's secret, by its registered method.
fn check_secret(
    client: &ClientInfo,
    client_id: &str,
    form: &Form,
    headers: &HeaderMap,
) -> Result<(), AuthFailure> {
    let method = client.token_endpoint_auth_method.as_deref();
    let presented = match method {
        Some("client_secret_basic") => Some(basic_secret(client_id, headers)?),
        Some("client_secret_post") => form.text("client_secret").map(str::to_owned),
        Some("none") => None,
        Some(other) => return refuse(format!("Unsupported auth method: {other}")),
        None => return refuse("Unsupported auth method: None"),
    };
    let stored = client.stored_secret();
    // A client registered for a secret method without a stored secret is
    // misconfigured: nothing above verified anything, so it must not pass.
    if method != Some("none") && stored.is_none() {
        return refuse(
            "Client is registered for secret-based authentication but has no stored secret",
        );
    }
    let Some(stored) = stored else {
        return Ok(());
    };
    let Some(presented) = presented.filter(|p| !p.is_empty()) else {
        return refuse("Client secret is required");
    };
    if !stored.matches(&presented) {
        return refuse("Invalid client_secret");
    }
    let expires_at = client.client_secret_expires_at.unwrap_or(0);
    if expires_at != 0 && expires_at < now() {
        return refuse("Client secret has expired");
    }
    Ok(())
}

/// The secret in an RFC 6749 section 2.3.1 `Basic` header, whose user must
/// be the form's `client_id`.  Both parts are URL-decoded.
fn basic_secret(client_id: &str, headers: &HeaderMap) -> Result<String, AuthFailure> {
    let header = headers
        .get(header::AUTHORIZATION)
        .map_or(&[][..], HeaderValue::as_bytes);
    let Some(encoded) = header.strip_prefix(b"Basic ") else {
        return refuse("Missing or invalid Basic authentication in Authorization header");
    };
    let invalid = || AuthFailure::Refused("Invalid Basic authentication header".to_owned());
    let decoded = python_b64decode(encoded).ok_or_else(invalid)?;
    let decoded = String::from_utf8(decoded).map_err(|_| invalid())?;
    let (user, secret) = decoded.split_once(':').ok_or_else(invalid)?;
    let unquote = |s: &str| {
        percent_encoding::percent_decode_str(s)
            .decode_utf8_lossy()
            .into_owned()
    };
    if unquote(user) != client_id {
        return refuse("Client ID mismatch in Basic auth");
    }
    Ok(unquote(secret))
}

/// Python's `base64.b64decode` without validation: it drops every byte
/// outside the alphabet, then needs whole, padded groups.
fn python_b64decode(encoded: &[u8]) -> Option<Vec<u8>> {
    let kept: Vec<u8> = encoded
        .iter()
        .copied()
        .filter(|b| b.is_ascii_alphanumeric() || matches!(b, b'+' | b'/' | b'='))
        .collect();
    let lenient = base64::engine::GeneralPurpose::new(
        &base64::alphabet::STANDARD,
        base64::engine::GeneralPurposeConfig::new().with_decode_allow_trailing_bits(true),
    );
    lenient.decode(kept).ok()
}

fn now() -> i64 {
    let since = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH);
    since.map_or(0, |d| i64::try_from(d.as_secs()).unwrap_or(i64::MAX))
}
