//! The bearer token check in front of the MCP endpoint: Python `FastMCP`'s
//! `RequireAuthMiddleware` with the MCP SDK's `BearerAuthBackend` that it
//! relies on.  The responses match Python's byte for byte, because clients
//! parse the challenge to find where to get a token.

use std::{
    convert::Infallible,
    fmt::Write as _,
    time::{SystemTime, UNIX_EPOCH},
};

use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use bytes::Bytes;
use http_body_util::{BodyExt, Full, combinators::BoxBody};

use super::{AuthProvider, DynAuthProvider, VerifyError, protected_resource_metadata_url};
use crate::AccessToken;

/// Python `FastMCP`'s `error_description` for a bearer token that did not
/// verify, which tells a person what to do.
const INVALID_TOKEN_DESCRIPTION: &str = "Authentication failed. The provided bearer token is invalid, expired, or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client and reconnect. Your client should automatically re-register and obtain new tokens.";

type Response = http::Response<BoxBody<Bytes, Infallible>>;

/// The bearer check for one MCP endpoint.
#[derive(Clone, Debug)]
pub(crate) struct Bearer {
    provider: DynAuthProvider,
    /// Read once, as Python reads the provider's required scopes when it
    /// builds the app.
    required: Vec<String>,
    /// The `scope` and `resource_metadata` parameters every challenge
    /// carries.
    challenge: Vec<String>,
}

impl Bearer {
    /// The check for `provider` in front of an endpoint at `mcp_path`.
    pub(crate) fn new(provider: DynAuthProvider, mcp_path: &str) -> Self {
        let mut challenge = Vec::new();
        let scopes = provider.challenge_scopes(None);
        if !scopes.is_empty() {
            challenge.push(format!("scope={}", quoted(&scopes.join(" "))));
        }
        if let Some(url) = served_metadata_url(&provider, mcp_path) {
            challenge.push(format!("resource_metadata={}", quoted(&url)));
        }
        Self {
            required: provider.required_scopes(),
            provider,
            challenge,
        }
    }

    /// The verified token of a request with `headers`, or the response that
    /// refuses it.
    pub(crate) async fn check(&self, headers: &HeaderMap) -> Result<AccessToken, Response> {
        let values = headers.get_all(header::AUTHORIZATION);
        // Per RFC 6750 section 3.1, a request with no bearer credentials
        // gets a challenge with no error, which is how a client learns that
        // it has to start the OAuth flow.  Another scheme, such as Basic,
        // counts as none.
        if !values.iter().any(is_bearer) {
            return Err(self.missing());
        }
        // The SDK's backend reads only the first Authorization header.
        let first = headers.get(header::AUTHORIZATION).filter(|v| is_bearer(v));
        let token = first.and_then(|value| std::str::from_utf8(&value.as_bytes()[7..]).ok());
        let Some(token) = token else {
            return Err(self.invalid());
        };
        let verified = match self.provider.verify_token(token).await {
            Ok(verified) => verified,
            Err(VerifyError::Invalid(reason)) => {
                tracing::debug!(%reason, "bearer token refused");
                return Err(self.invalid());
            }
            Err(error) => {
                tracing::error!(%error, "bearer token verification failed");
                return Err(internal_error());
            }
        };
        // Python reads an expiry of 0 as none.
        if verified.expires_at.is_some_and(|at| at != 0 && at < now()) {
            return Err(self.invalid());
        }
        let missing = self.required.iter().find(|s| !verified.scopes.contains(s));
        if let Some(scope) = missing {
            let description = format!("Required scope: {scope}");
            return Err(self.refuse(StatusCode::FORBIDDEN, "insufficient_scope", &description));
        }
        Ok(verified)
    }

    fn missing(&self) -> Response {
        let challenge = if self.challenge.is_empty() {
            "Bearer".to_owned()
        } else {
            format!("Bearer {}", self.challenge.join(", "))
        };
        let mut response = http::Response::new(Full::new(Bytes::new()).boxed());
        *response.status_mut() = StatusCode::UNAUTHORIZED;
        let headers = response.headers_mut();
        headers.insert(header::CONTENT_LENGTH, HeaderValue::from_static("0"));
        headers.insert(header::WWW_AUTHENTICATE, header_value(challenge));
        response
    }

    fn invalid(&self) -> Response {
        let status = StatusCode::UNAUTHORIZED;
        self.refuse(status, "invalid_token", INVALID_TOKEN_DESCRIPTION)
    }

    /// An OAuth error with its challenge, and a JSON body as Python's
    /// `json.dumps` writes it, which clients may compare as text.
    fn refuse(&self, status: StatusCode, code: &str, description: &str) -> Response {
        let mut params = vec![
            format!("error={}", quoted(code)),
            format!("error_description={}", quoted(description)),
        ];
        params.extend(self.challenge.iter().cloned());
        let body = format!(
            "{{\"error\": {}, \"error_description\": {}}}",
            python_json_string(code),
            python_json_string(description),
        );
        let length = body.len().to_string();
        let mut response = http::Response::new(Full::new(Bytes::from(body)).boxed());
        *response.status_mut() = status;
        let headers = response.headers_mut();
        headers.insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("application/json"),
        );
        headers.insert(header::CONTENT_LENGTH, header_value(length));
        let challenge = format!("Bearer {}", params.join(", "));
        headers.insert(header::WWW_AUTHENTICATE, header_value(challenge));
        response
    }
}

/// The protected resource metadata URL that challenges advertise, which is
/// the provider's only when one of its routes serves it, as in Python, so a
/// challenge never points a client at a URL that answers 404.
fn served_metadata_url(provider: &DynAuthProvider, mcp_path: &str) -> Option<String> {
    let resource = provider.resource_url(mcp_path)?;
    let url = protected_resource_metadata_url(&resource)?;
    let path = url.parse::<http::Uri>().ok()?.path().to_owned();
    let routes = provider.routes(mcp_path);
    routes
        .iter()
        .any(|route| route.path() == path)
        .then_some(url)
}

/// Whether an `Authorization` value has the `Bearer` scheme, in any case,
/// followed by a space, as the SDK reads it.
fn is_bearer(value: &HeaderValue) -> bool {
    let scheme = value.as_bytes().get(..7);
    scheme.is_some_and(|scheme| scheme.eq_ignore_ascii_case(b"bearer "))
}

/// `text` as an HTTP quoted string, with `"` and `\` escaped as RFC 9110
/// section 5.6.4 says, so a scope that holds a quote cannot end the
/// parameter early and add one of its own.
fn quoted(text: &str) -> String {
    let mut out = String::with_capacity(text.len() + 2);
    out.push('"');
    for c in text.chars() {
        if matches!(c, '"' | '\\') {
            out.push('\\');
        }
        out.push(c);
    }
    out.push('"');
    out
}

/// A header value from text the check built, which never holds a byte a
/// header refuses unless a provider's scope or URL does.  Such a byte is
/// replaced, rather than failing the request.
fn header_value(text: String) -> HeaderValue {
    HeaderValue::try_from(text).unwrap_or_else(|error| {
        tracing::warn!(%error, "a WWW-Authenticate challenge holds a byte a header cannot carry");
        HeaderValue::from_static("Bearer")
    })
}

fn internal_error() -> Response {
    let mut response =
        http::Response::new(Full::new(Bytes::from_static(b"Internal Server Error")).boxed());
    *response.status_mut() = StatusCode::INTERNAL_SERVER_ERROR;
    let value = HeaderValue::from_static("text/plain; charset=utf-8");
    response.headers_mut().insert(header::CONTENT_TYPE, value);
    response
}

fn now() -> i64 {
    let elapsed = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default();
    i64::try_from(elapsed.as_secs()).unwrap_or(i64::MAX)
}

/// `text` as Python's `json.dumps` writes a string: every character
/// outside printable ASCII escaped, as `\uXXXX` or a surrogate pair.
fn python_json_string(text: &str) -> String {
    let mut out = String::with_capacity(text.len() + 2);
    out.push('"');
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            ' '..='~' => out.push(c),
            _ => {
                let mut units = [0; 2];
                for unit in c.encode_utf16(&mut units) {
                    let _ = write!(out, "\\u{unit:04x}");
                }
            }
        }
    }
    out.push('"');
    out
}
