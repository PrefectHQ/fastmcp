//! The requests an [`OAuthProxy`](crate::OAuthProxy) makes to its upstream
//! identity provider's token and revocation endpoints: Python `FastMCP`'s
//! `upstream.py`, which uses authlib's `AsyncOAuth2Client`.
//!
//! It sends the requests authlib sends: a form body with empty parameters
//! left out, and the proxy's credentials in a `Basic` header of the
//! unescaped ID and secret, in the body, or only the ID in the body.  It
//! returns the whole token response, which the proxy keeps.

use std::{sync::Arc, time::Duration};

use base64::Engine as _;
use fastmcp::store::Clock;
use serde_json::{Map, Value};

use crate::ConfigError;

/// How the proxy authenticates to the upstream token endpoint (RFC 6749
/// section 2.3): Python `FastMCP`'s `token_endpoint_auth_method`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[non_exhaustive]
pub enum UpstreamAuthMethod {
    /// The client ID and secret in an HTTP `Basic` header, the default
    /// with a secret.
    ClientSecretBasic,
    /// The client ID and secret in the form body.
    ClientSecretPost,
    /// Only the client ID in the form body, the default without a secret.
    None,
}

/// How long each request to the upstream provider may take, Python's
/// `HTTP_TIMEOUT_SECONDS`.
pub(crate) const TIMEOUT: Duration = Duration::from_secs(30);

/// The most of an upstream response the proxy reads.
const MAX_RESPONSE: usize = 1 << 20;

/// Why the upstream provider did not issue tokens.
#[derive(Debug, thiserror::Error)]
pub(crate) enum UpstreamError {
    /// It answered with an OAuth error.
    #[error("the upstream provider answered {error}")]
    OAuth {
        /// The `error` member.
        error: String,
    },
    /// The request failed, or the answer was not a token response.  The
    /// text never quotes the response, which could echo a credential.
    #[error("the upstream token request failed: {0}")]
    Failed(String),
    /// A hook that shapes the request panicked.
    #[error(transparent)]
    Hook(#[from] crate::proxy::HookPanicked),
}

/// A JSON object, as a token response is.
pub(crate) type JsonObject = Map<String, Value>;

/// Makes the proxy's requests to the upstream provider.
#[derive(Clone)]
pub(crate) struct UpstreamClient {
    pub(crate) client_id: String,
    pub(crate) client_secret: Option<String>,
    pub(crate) method: UpstreamAuthMethod,
    pub(crate) http: reqwest::Client,
    pub(crate) clock: Arc<dyn Clock>,
}

// Written by hand so that the secret never reaches a log.
impl std::fmt::Debug for UpstreamClient {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("UpstreamClient")
            .field("client_id", &self.client_id)
            .field("method", &self.method)
            .finish_non_exhaustive()
    }
}

impl UpstreamClient {
    /// Redeems an authorization code, authlib's `fetch_token`.
    pub(crate) async fn fetch_token(
        &self,
        url: &str,
        params: Vec<(String, String)>,
    ) -> Result<JsonObject, UpstreamError> {
        let mut form = vec![("grant_type".to_owned(), "authorization_code".to_owned())];
        form.extend(params.into_iter().filter(|(_, v)| !v.is_empty()));
        self.request_token(url, form).await
    }

    /// Refreshes, authlib's `refresh_token`.  When the provider does not
    /// rotate the refresh token, the response gets the one presented.
    pub(crate) async fn refresh_token(
        &self,
        url: &str,
        refresh_token: &str,
        params: Vec<(String, String)>,
    ) -> Result<JsonObject, UpstreamError> {
        let mut form = vec![
            ("grant_type".to_owned(), "refresh_token".to_owned()),
            ("refresh_token".to_owned(), refresh_token.to_owned()),
        ];
        form.extend(params.into_iter().filter(|(_, v)| !v.is_empty()));
        let mut token = self.request_token(url, form).await?;
        token
            .entry("refresh_token")
            .or_insert_with(|| refresh_token.into());
        Ok(token)
    }

    /// Posts `form` to the token endpoint and returns the token response,
    /// with `expires_at` added from `expires_in` as authlib adds it.
    async fn request_token(
        &self,
        url: &str,
        mut form: Vec<(String, String)>,
    ) -> Result<JsonObject, UpstreamError> {
        let mut authorization = None;
        match self.method {
            UpstreamAuthMethod::ClientSecretBasic => {
                let secret = self.client_secret.as_deref().unwrap_or_default();
                authorization = Some(basic(&latin1(&format!("{}:{secret}", self.client_id))?));
            }
            UpstreamAuthMethod::ClientSecretPost => {
                form.push(("client_id".into(), self.client_id.clone()));
                let secret = self.client_secret.clone().unwrap_or_default();
                form.push(("client_secret".into(), secret));
            }
            UpstreamAuthMethod::None => form.push(("client_id".into(), self.client_id.clone())),
        }
        let (status, body) = self.post(url, authorization, &form).await?;
        if status >= 500 {
            return Err(UpstreamError::Failed(format!("status {status}")));
        }
        let Ok(Value::Object(mut token)) = serde_json::from_slice::<Value>(&body) else {
            return Err(UpstreamError::Failed(
                "the response is not a JSON object".into(),
            ));
        };
        if let Some(error) = token.get("error") {
            let error = error
                .as_str()
                .map_or_else(|| status.to_string(), str::to_owned);
            return Err(UpstreamError::OAuth { error });
        }
        // Python reads a 4xx response without an error member as a token,
        // and fails later; refusing it here gives the same outcome sooner.
        if status >= 400 {
            return Err(UpstreamError::Failed(format!("status {status}")));
        }
        if token
            .get("access_token")
            .and_then(Value::as_str)
            .is_none_or(str::is_empty)
        {
            return Err(UpstreamError::Failed(
                "the response has no access_token".into(),
            ));
        }
        if let Some(expires_at) = int_field(&token, "expires_at") {
            token.insert("expires_at".into(), expires_at.into());
        } else if let Some(expires_in) = int_field(&token, "expires_in").filter(|n| *n != 0) {
            let now = crate::proxy::unix_seconds(self.clock.now());
            token.insert("expires_at".into(), now.saturating_add(expires_in).into());
        }
        Ok(token)
    }

    /// Asks the revocation endpoint to revoke `token` (RFC 7009), with a
    /// `Basic` header when the proxy has a secret and only its client ID
    /// otherwise.  The answer is not read: revocation is best effort, as in
    /// Python.
    pub(crate) async fn revoke(&self, url: &str, token: &str) -> Result<(), UpstreamError> {
        let mut form = vec![("token".to_owned(), token.to_owned())];
        let authorization = self
            .client_secret
            .as_ref()
            .map(|secret| basic(format!("{}:{secret}", self.client_id).as_bytes()));
        if authorization.is_none() {
            form.push(("client_id".into(), self.client_id.clone()));
        }
        self.post(url, authorization, &form).await.map(|_| ())
    }

    /// Sends `form` to one of the endpoints the proxy was configured with,
    /// and returns the status and body.
    async fn post(
        &self,
        url: &str,
        authorization: Option<String>,
        form: &[(String, String)],
    ) -> Result<(u16, Vec<u8>), UpstreamError> {
        let failed = |error: reqwest::Error| UpstreamError::Failed(error.without_url().to_string());
        let body = url::form_urlencoded::Serializer::new(String::new())
            .extend_pairs(form)
            .finish();
        let mut request = self
            .http
            .post(url)
            .timeout(TIMEOUT)
            .header("accept", "application/json")
            .header(
                "content-type",
                "application/x-www-form-urlencoded;charset=UTF-8",
            )
            .body(body);
        if let Some(authorization) = authorization {
            request = request.header("authorization", authorization);
        }
        let mut response = request.send().await.map_err(failed)?;
        let status = response.status().as_u16();
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(failed)? {
            body.extend_from_slice(&chunk);
            if body.len() > MAX_RESPONSE {
                return Err(UpstreamError::Failed("the response is too large".into()));
            }
        }
        Ok((status, body))
    }
}

/// An HTTP `Basic` credential of `bytes`.
fn basic(bytes: &[u8]) -> String {
    let encoded = base64::engine::general_purpose::STANDARD.encode(bytes);
    format!("Basic {encoded}")
}

/// A client that follows no redirects, so a token endpoint cannot send the
/// proxy's credentials elsewhere.
pub(crate) fn no_redirects() -> Result<reqwest::Client, ConfigError> {
    let client = reqwest::Client::builder().redirect(reqwest::redirect::Policy::none());
    client.build().map_err(client_error)
}

/// The configuration error for an HTTP client that cannot be built.
#[expect(
    clippy::needless_pass_by_value,
    reason = "map_err passes the error by value"
)]
fn client_error(error: reqwest::Error) -> ConfigError {
    ConfigError::new(format!("the HTTP client cannot be built: {error}"))
}

/// `text` as Latin-1, as authlib encodes `Basic` credentials.
fn latin1(text: &str) -> Result<Vec<u8>, UpstreamError> {
    text.chars()
        .map(|c| u8::try_from(u32::from(c)).ok())
        .collect::<Option<Vec<u8>>>()
        .ok_or_else(|| {
            UpstreamError::Failed(
                "the upstream client ID and secret must be Latin-1 for client_secret_basic".into(),
            )
        })
}

/// A member of a token response read as Python's `int()` reads it: a JSON
/// number, with any fraction dropped, or a string of digits.  A number past
/// the `i64` range is held at 2^62 or -2^62.
pub(crate) fn int_field(object: &JsonObject, name: &str) -> Option<i64> {
    match object.get(name)? {
        Value::Number(number) => number.as_i64().or_else(|| number.as_f64().map(saturate)),
        Value::String(text) => int_text(text.trim()),
        _ => None,
    }
}

/// A string of digits with an optional sign, as Python's `int()` reads it,
/// held at 2^62 or -2^62 past the `i64` range.
fn int_text(text: &str) -> Option<i64> {
    let digits = text.strip_prefix(['-', '+']).unwrap_or(text);
    let numeric = !digits.is_empty() && digits.bytes().all(|b| b.is_ascii_digit());
    let held = if text.starts_with('-') {
        -(1 << 62)
    } else {
        1 << 62
    };
    numeric.then(|| text.parse().unwrap_or(held))
}

/// `value` as an integer, held at 2^62 or -2^62 past them.
#[expect(
    clippy::cast_possible_truncation,
    clippy::cast_precision_loss,
    reason = "the value is clamped to a range an i64 holds exactly"
)]
pub(crate) fn saturate(value: f64) -> i64 {
    const LIMIT: f64 = (1_i64 << 62) as f64;
    value.clamp(-LIMIT, LIMIT) as i64
}

/// The scopes of a token response's `scope` member, read as Python
/// `FastMCP`'s `parse_scopes` reads them: a list, a JSON array in a string,
/// or scopes separated by spaces or commas.
pub(crate) fn parse_scopes(value: &Value) -> Option<Vec<String>> {
    let items = match value {
        Value::Array(items) => items.clone(),
        Value::String(text) => {
            let text = text.trim();
            match serde_json::from_str::<Vec<Value>>(text) {
                Ok(items) if text.starts_with('[') => items,
                _ => {
                    let text = text.replace(',', " ");
                    return Some(text.split_whitespace().map(str::to_owned).collect());
                }
            }
        }
        _ => return None,
    };
    let text = |item: Value| match item {
        Value::String(text) => text,
        other => other.to_string(),
    };
    Some(
        items
            .into_iter()
            .map(|item| text(item).trim().to_owned())
            .filter(|s| !s.is_empty())
            .collect(),
    )
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{client_error, int_field, parse_scopes};

    #[test]
    fn a_client_error_says_the_client_cannot_be_built() {
        let error = reqwest::Client::new().get("not a url").build().unwrap_err();
        let message = client_error(error).to_string();
        assert!(
            message.starts_with("the HTTP client cannot be built: "),
            "{message}"
        );
    }

    #[rstest]
    #[case::integer(json!(3600), Some(3600))]
    #[case::fraction(json!(3600.9), Some(3600))]
    #[case::text(json!(" 60 "), Some(60))]
    #[case::text_fraction(json!("1.5"), None)]
    #[case::huge(json!(1e300), Some(1 << 62))]
    #[case::negative_huge(json!(-1e300), Some(-(1 << 62)))]
    #[case::unsigned_past_i64(json!(18_446_744_073_709_551_615_u64), Some(1 << 62))]
    #[case::boolean(json!(true), None)]
    #[case::text_past_i64(json!("99999999999999999999"), Some(1 << 62))]
    #[case::negative_text_past_i64(json!("-99999999999999999999"), Some(-(1 << 62)))]
    #[case::signed_text(json!("+5"), Some(5))]
    #[case::sign_only(json!("-"), None)]
    #[case::not_digits(json!("1e5"), None)]
    fn int_field_reads_numbers_as_pythons_int_does(
        #[case] value: Value,
        #[case] expected: Option<i64>,
    ) {
        let object = json!({"n": value});
        assert_eq!(int_field(object.as_object().unwrap(), "n"), expected);
    }

    #[rstest]
    #[case::list(json!(["a", " b ", "", 1]), Some(vec!["a", "b", "1"]))]
    #[case::spaces(json!("a  b"), Some(vec!["a", "b"]))]
    #[case::commas(json!("a,b, c"), Some(vec!["a", "b", "c"]))]
    #[case::json_text(json!("[\"a\", \"b\"]"), Some(vec!["a", "b"]))]
    #[case::bad_json_text(json!("[a b"), Some(vec!["[a", "b"]))]
    #[case::number(json!(1), None)]
    fn parse_scopes_reads_what_providers_send(
        #[case] value: Value,
        #[case] expected: Option<Vec<&str>>,
    ) {
        let expected = expected.map(|s| s.into_iter().map(str::to_owned).collect::<Vec<_>>());
        assert_eq!(parse_scopes(&value), expected);
    }
}
