//! [`IntrospectionTokenVerifier`], the port of Python `FastMCP`'s
//! `IntrospectionTokenVerifier`.

use std::{
    fmt::{self, Write as _},
    time::Duration,
};

use base64::{Engine, engine::general_purpose::STANDARD};
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, VerifyError},
    protocol::JsonObject,
};
use serde_json::Value;

use crate::{
    ConfigError, error_text, http_client,
    jwt::now,
    python,
    token_cache::{DEFAULT_MAX_SIZE, TokenCache},
    url::{BaseUrls, check},
};

/// The cap on an introspection response, a guard against a misbehaving
/// endpoint.
const MAX_RESPONSE: usize = 1 << 20;

/// How an [`IntrospectionTokenVerifier`] authenticates to the
/// introspection endpoint, from RFC 6749.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub enum ClientAuthMethod {
    /// The client ID and secret in an HTTP Basic `Authorization` header.
    #[default]
    ClientSecretBasic,
    /// The client ID and secret in the form body.
    ClientSecretPost,
}

/// Verifies opaque tokens with an RFC 7662 token introspection endpoint,
/// with the rules of Python `FastMCP`'s `IntrospectionTokenVerifier`: the
/// response must be 200 with `active` true, `exp` must not have passed, and
/// the audience and required scopes must match when they are configured.
/// `active` must be the JSON boolean `true`, as RFC 7662 says; Python also
/// accepts any value it counts as true, such as the string `"false"`.
///
/// With no audience, a token the endpoint calls active passes whatever
/// service it was issued for, and the verifier logs a warning when it is
/// built.  The MCP spec says a server MUST refuse tokens that were not
/// issued for it, so configure an audience unless the authorization server
/// issues tokens only for this server.
/// Every failure, an endpoint that cannot be reached included, refuses the
/// token, as in Python.
///
/// ```
/// use std::time::Duration;
///
/// use fastmcp_auth::IntrospectionTokenVerifier;
///
/// let verifier = IntrospectionTokenVerifier::builder(
///     "https://auth.example.com/oauth/introspect",
///     "notes-api",
///     "the client secret",
/// )
/// .required_scopes(["notes:read"])
/// .cache_ttl(Duration::from_secs(60))
/// .build()?;
/// # Ok::<(), fastmcp_auth::ConfigError>(())
/// ```
pub struct IntrospectionTokenVerifier {
    url: String,
    client_id: String,
    client_secret: String,
    method: ClientAuthMethod,
    audiences: Vec<String>,
    required_scopes: Vec<String>,
    urls: BaseUrls,
    client: reqwest::Client,
    timeout: Duration,
    cache: Option<TokenCache>,
}

// Written by hand so that the client secret never reaches a log.
impl fmt::Debug for IntrospectionTokenVerifier {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("IntrospectionTokenVerifier")
            .field("url", &self.url)
            .field("client_id", &self.client_id)
            .field("method", &self.method)
            .field("audiences", &self.audiences)
            .field("required_scopes", &self.required_scopes)
            .finish_non_exhaustive()
    }
}

/// Configures an [`IntrospectionTokenVerifier`].
#[must_use]
pub struct IntrospectionTokenVerifierBuilder {
    url: String,
    client_id: String,
    client_secret: String,
    method: ClientAuthMethod,
    timeout: Duration,
    audiences: Vec<String>,
    required_scopes: Vec<String>,
    urls: BaseUrls,
    cache_ttl: Duration,
    max_cache_size: usize,
    client: Option<reqwest::Client>,
}

impl fmt::Debug for IntrospectionTokenVerifierBuilder {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("IntrospectionTokenVerifierBuilder")
            .field("url", &self.url)
            .field("client_id", &self.client_id)
            .finish_non_exhaustive()
    }
}

impl IntrospectionTokenVerifierBuilder {
    /// How the credentials are sent; [`ClientAuthMethod::ClientSecretBasic`]
    /// by default.
    pub fn client_auth_method(mut self, method: ClientAuthMethod) -> Self {
        self.method = method;
        self
    }

    /// How long each introspection request may take before the token is
    /// refused, whatever the client: 10 seconds by default, as Python's.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    /// Adds an audience of which a token's `aud` must name at least one.
    /// With none, the audience is left to the authorization server.
    pub fn audience(mut self, audience: impl Into<String>) -> Self {
        self.audiences.push(audience.into());
        self
    }

    /// The scopes every token must grant.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = scopes.into_iter().map(Into::into).collect();
        self
    }

    /// The server's public URL, which the resource URL is built from.
    pub fn base_url(mut self, url: impl Into<String>) -> Self {
        self.urls.base_url = Some(url.into());
        self
    }

    /// How long a successful verification is reused without asking the
    /// endpoint again, never past the token's expiry.  Zero, the default,
    /// asks on every request, so a revoked token stops working at once.
    pub fn cache_ttl(mut self, ttl: Duration) -> Self {
        self.cache_ttl = ttl;
        self
    }

    /// The cap on cached verifications; 10,000 by default.
    pub fn max_cache_size(mut self, size: usize) -> Self {
        self.max_cache_size = size;
        self
    }

    /// The client that sends the requests, in place of one with the
    /// [`timeout`](Self::timeout) that follows no redirects.
    pub fn http_client(mut self, client: reqwest::Client) -> Self {
        self.client = Some(client);
        self
    }

    /// The verifier.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] when the endpoint or the base URL is not an http or
    /// https URL, or an audience is empty.
    pub fn build(self) -> Result<IntrospectionTokenVerifier, ConfigError> {
        check("introspection_url", &self.url)?;
        self.urls.check()?;
        if self.audiences.iter().any(String::is_empty) {
            return Err(ConfigError::new("audience must contain nonempty strings"));
        }
        if self.audiences.is_empty() {
            tracing::warn!(
                url = self.url,
                "IntrospectionTokenVerifier has no audience, so it accepts tokens issued for any service; the MCP spec says a server MUST refuse tokens not issued for it"
            );
        }
        let client = match self.client {
            Some(client) => client,
            None => http_client(self.timeout)?,
        };
        let cache = (!self.cache_ttl.is_zero()).then(|| {
            let size = if self.max_cache_size == 0 {
                DEFAULT_MAX_SIZE
            } else {
                self.max_cache_size
            };
            TokenCache::new(self.cache_ttl, size)
        });
        Ok(IntrospectionTokenVerifier {
            url: self.url,
            client_id: self.client_id,
            client_secret: self.client_secret,
            method: self.method,
            audiences: self.audiences,
            required_scopes: self.required_scopes,
            urls: self.urls,
            client,
            timeout: self.timeout,
            cache,
        })
    }
}

impl IntrospectionTokenVerifier {
    /// A builder for a verifier that asks the endpoint at `url`,
    /// authenticating as `client_id` with `client_secret`.
    pub fn builder(
        url: impl Into<String>,
        client_id: impl Into<String>,
        client_secret: impl Into<String>,
    ) -> IntrospectionTokenVerifierBuilder {
        IntrospectionTokenVerifierBuilder {
            url: url.into(),
            client_id: client_id.into(),
            client_secret: client_secret.into(),
            method: ClientAuthMethod::default(),
            timeout: Duration::from_secs(10),
            audiences: Vec::new(),
            required_scopes: Vec::new(),
            urls: BaseUrls::default(),
            cache_ttl: Duration::ZERO,
            max_cache_size: DEFAULT_MAX_SIZE,
            client: None,
        }
    }

    async fn verify(&self, token: &str) -> Result<AccessToken, String> {
        if let Some(cached) = self.cache.as_ref().and_then(|cache| cache.get(token)) {
            return Ok(cached);
        }
        // The timeout holds whatever the client's own, because a client an
        // application gives, such as `reqwest::Client::new()`, may have none.
        let timeout = self.timeout;
        let data = tokio::time::timeout(timeout, self.introspect(token)).await;
        let data = data.unwrap_or_else(|_| Err(format!("no answer within {timeout:?}")));
        let data = data.map_err(|error| format!("introspection failed: {error}"))?;
        let verified = self.check(data, token)?;
        if let Some(cache) = &self.cache {
            cache.set(token, &verified, now());
        }
        Ok(verified)
    }

    /// Posts `token` to the endpoint and returns the JSON object it
    /// answers with.
    async fn introspect(&self, token: &str) -> Result<JsonObject, String> {
        let mut body = format!("token={}&token_type_hint=access_token", form(token));
        let mut request = self.client.post(&self.url);
        match self.method {
            ClientAuthMethod::ClientSecretPost => {
                let credentials = [&self.client_id, &self.client_secret].map(|s| form(s));
                let _ = write!(
                    body,
                    "&client_id={}&client_secret={}",
                    credentials[0], credentials[1]
                );
            }
            ClientAuthMethod::ClientSecretBasic => {
                // Python joins the credentials as they are, without the
                // form encoding RFC 6749 section 2.3.1 asks for, so a secret
                // with a colon or a percent sign reaches the endpoint the
                // same way.
                let credentials = format!("{}:{}", self.client_id, self.client_secret);
                let value = format!("Basic {}", STANDARD.encode(credentials));
                request = request.header(http::header::AUTHORIZATION, value);
            }
        }
        let request = request
            .header(
                http::header::CONTENT_TYPE,
                "application/x-www-form-urlencoded",
            )
            .header(http::header::ACCEPT, "application/json")
            .body(body);
        let mut response = request.send().await.map_err(error_text)?;
        if response.status() != http::StatusCode::OK {
            return Err(format!("HTTP {}", response.status().as_u16()));
        }
        let mut raw = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(error_text)? {
            raw.extend_from_slice(&chunk);
            if raw.len() > MAX_RESPONSE {
                return Err("the response is too large".to_owned());
            }
        }
        serde_json::from_slice(&raw).map_err(|_| "the response is not a JSON object".to_owned())
    }

    /// Applies Python's rules to an introspection response, in Python's
    /// order.
    fn check(&self, data: JsonObject, token: &str) -> Result<AccessToken, String> {
        // RFC 7662 makes active a boolean.  Python takes any value it
        // counts as true, so "false" would pass there; only true passes here.
        if data.get("active") != Some(&Value::Bool(true)) {
            return Err("the token is not active".to_owned());
        }
        let client_id = introspected_client_id(&data)?;
        let exp = data.get("exp");
        if exp.is_some_and(python::truthy)
            && exp.and_then(python::number).is_none_or(|exp| exp < now())
        {
            return Err("the token has expired".to_owned());
        }
        // Python stores int(exp), which refuses what is not a number.  An
        // exp of 0 or false is stored as 0, which the bearer check reads as
        // no expiry, as Python's does.
        let expires_at = match exp {
            None | Some(Value::Null) => None,
            Some(exp) => {
                let exp = python::number(exp).ok_or("the token's exp is not a number")?;
                #[expect(
                    clippy::cast_possible_truncation,
                    reason = "the cast saturates, so an exp past i64 never expires, as in Python"
                )]
                Some(exp.trunc() as i64)
            }
        };
        if !self.audiences.is_empty() && !audience_matches(data.get("aud"), &self.audiences) {
            return Err(format!(
                "the audience {:?} is not accepted",
                data.get("aud")
            ));
        }
        let scopes = introspected_scopes(data.get("scope"))?;
        if let Some(missing) = self.required_scopes.iter().find(|s| !scopes.contains(s)) {
            return Err(format!("the token lacks the required scope {missing:?}"));
        }
        let subject = match data.get("sub") {
            None | Some(Value::Null) => None,
            Some(Value::String(sub)) => Some(sub.clone()),
            Some(_) => return Err("the token's sub is not a string".to_owned()),
        };
        let mut verified = AccessToken::new(token, client_id, scopes);
        verified.expires_at = expires_at;
        verified.subject = subject;
        verified.claims = data;
        Ok(verified)
    }
}

impl AuthProvider for IntrospectionTokenVerifier {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        self.verify(token).await.map_err(VerifyError::Invalid)
    }

    fn required_scopes(&self) -> Vec<String> {
        self.required_scopes.clone()
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        self.urls.resource_url(mcp_path)
    }

    /// The endpoint, as Python describes an `IntrospectionTokenVerifier`.
    fn source_descriptor(&self) -> JsonObject {
        let mut descriptor = JsonObject::new();
        descriptor.insert("introspection_url".into(), self.url.clone().into());
        descriptor
    }
}

/// `client_id` when Python counts it as true, and otherwise `sub` as
/// Python's `str` writes it, even when `sub` is null, or `unknown` when
/// there is no `sub`.
fn introspected_client_id(data: &JsonObject) -> Result<String, String> {
    let value = match data.get("client_id").filter(|id| python::truthy(id)) {
        Some(id) => id,
        None => match data.get("sub") {
            Some(sub) => sub,
            None => return Ok("unknown".to_owned()),
        },
    };
    python::text(value).ok_or_else(|| "the token's client ID is a list or an object".to_owned())
}

/// Whether `aud`, a nonempty string or a nonempty list of nonempty
/// strings, names one of the accepted audiences.
fn audience_matches(aud: Option<&Value>, accepted: &[String]) -> bool {
    let audiences = match aud {
        Some(Value::String(one)) => vec![one.as_str()],
        Some(Value::Array(items)) => {
            let strings: Option<Vec<&str>> = items.iter().map(Value::as_str).collect();
            strings.unwrap_or_default()
        }
        _ => Vec::new(),
    };
    let well_formed = !audiences.is_empty() && audiences.iter().all(|a| !a.is_empty());
    well_formed
        && accepted
            .iter()
            .any(|want| audiences.contains(&want.as_str()))
}

/// `scope` as Python reads it: a string split on whitespace, or a list
/// whose items Python counts as true, each written as Python's `str` writes
/// it.  Any other value grants no scope.
fn introspected_scopes(scope: Option<&Value>) -> Result<Vec<String>, String> {
    match scope {
        Some(Value::String(scope)) => Ok(python::split(scope)),
        Some(Value::Array(items)) => items
            .iter()
            .filter(|item| python::truthy(item))
            .map(|item| {
                python::text(item).ok_or_else(|| "a scope is a list or an object".to_owned())
            })
            .collect(),
        _ => Ok(Vec::new()),
    }
}

/// `text` form-encoded as Python's `urllib.parse.quote_plus` encodes it:
/// letters, digits, and `_.-~` as they are, a space as `+`, and every other
/// byte as `%XX`.
fn form(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    for byte in text.bytes() {
        match byte {
            b'a'..=b'z' | b'A'..=b'Z' | b'0'..=b'9' | b'_' | b'.' | b'-' | b'~' => {
                out.push(char::from(byte));
            }
            b' ' => out.push('+'),
            _ => drop(write!(out, "%{byte:02X}")),
        }
    }
    out
}

#[cfg(test)]
mod tests {
    #[test]
    fn form_encodes_like_quote_plus() {
        assert_eq!(super::form("a b:c/d~e*f\u{e9}"), "a+b%3Ac%2Fd~e%2Af%C3%A9");
    }
}
