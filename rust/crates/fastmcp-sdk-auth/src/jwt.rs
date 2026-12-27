//! [`JwtVerifier`], the port of Python `FastMCP`'s `JWTVerifier`.

use std::time::{Duration, SystemTime, UNIX_EPOCH};

use fastmcp::{
    AccessToken,
    auth::{AuthProvider, VerifyError},
    protocol::JsonObject,
};
use jsonwebtoken::{DecodingKey, crypto::aws_lc};
use serde_json::Value;
use tokio::sync::watch;

use crate::{
    ConfigError, http_client,
    jwks::{Fetch, JwksCache, MAX_SSRF_SIZE},
    jws::{Jws, object},
    keys::{Algorithm, looks_like_pem, static_key},
    python, ssrf,
    url::BaseUrls,
};

/// How far ahead of this server's clock a token's `nbf` may be, so a token
/// from an issuer whose clock runs slightly ahead is not refused the moment
/// it is issued.
const NBF_SKEW: f64 = 30.0;

/// Python's `jwks_refresh_interval`.
const REFRESH_INTERVAL: Duration = Duration::from_secs(30);

/// The timeout of the default JWKS client, Python's.
const FETCH_TIMEOUT: Duration = Duration::from_secs(10);

/// The whole-fetch timeout of an SSRF-safe JWKS fetch, Python's.
const SSRF_OVERALL_TIMEOUT: Duration = Duration::from_secs(30);

/// Verifies JWT bearer tokens signed with a static key or with a key from
/// a JSON Web Key Set, with the rules of Python `FastMCP`'s `JWTVerifier`:
///
/// - the token's `alg` must be the configured [`Algorithm`];
/// - `exp` must not have passed, and a token without `exp` does not expire;
/// - `nbf` must not be more than 30 seconds ahead;
/// - `iss` must be one of the configured issuers, when there are any;
/// - `aud`, a string or a list, must name one of the configured audiences,
///   when there are any.  With none, a token for any audience passes and
///   the builder logs a warning.  The MCP spec says a server MUST refuse
///   tokens that were not issued for it, so configure an audience;
/// - the token must grant every required scope.  Scopes come from the
///   `scope` claim, a space-separated string or a list, or else from `scp`.
///
/// The client ID is the first of `client_id`, `azp`, and `sub` that is set,
/// or `unknown`.  Every refusal, a key set that cannot be fetched included,
/// is [`VerifyError::Invalid`], as in Python.
///
/// ```
/// use fastmcp_auth::{Algorithm, JwtVerifier};
///
/// let verifier = JwtVerifier::builder()
///     .jwks_uri("https://auth.example.com/.well-known/jwks.json")
///     .issuer("https://auth.example.com")
///     .audience("https://api.example.com/mcp")
///     .algorithm(Algorithm::RS256)
///     .required_scopes(["notes:read"])
///     .build()?;
/// # Ok::<(), fastmcp_auth::ConfigError>(())
/// ```
#[derive(Debug)]
pub struct JwtVerifier {
    algorithm: Algorithm,
    keys: Keys,
    issuers: Vec<String>,
    audiences: Vec<String>,
    resource_audience: Option<watch::Receiver<String>>,
    permissions_claim: Option<String>,
    required_scopes: Vec<String>,
    urls: BaseUrls,
}

/// Where a verifier's keys come from.
#[derive(Debug)]
enum Keys {
    Static(DecodingKey),
    Jwks(Box<JwksCache>),
}

/// Configures a [`JwtVerifier`].  Give exactly one of
/// [`public_key`](Self::public_key) and [`jwks_uri`](Self::jwks_uri).
#[derive(Debug, Default)]
#[must_use]
pub struct JwtVerifierBuilder {
    public_key: Option<String>,
    jwks_uri: Option<String>,
    issuers: Vec<String>,
    audiences: Vec<String>,
    resource_audience: Option<watch::Receiver<String>>,
    permissions_claim: Option<String>,
    algorithm: Algorithm,
    required_scopes: Vec<String>,
    urls: BaseUrls,
    ssrf_safe: bool,
    http_client: Option<reqwest::Client>,
    refresh_interval: Option<Duration>,
    timeout: Option<Duration>,
}

impl JwtVerifierBuilder {
    /// The PEM public key that signs tokens, or for HS256, HS384, and HS512,
    /// the shared secret.
    pub fn public_key(mut self, key: impl Into<String>) -> Self {
        self.public_key = Some(key.into());
        self
    }

    /// The URL of the JSON Web Key Set that holds the signing keys, which
    /// the verifier fetches and refreshes.
    pub fn jwks_uri(mut self, uri: impl Into<String>) -> Self {
        self.jwks_uri = Some(uri.into());
        self
    }

    /// Adds an issuer that a token's `iss` may name.  With none, `iss` is
    /// not checked.
    pub fn issuer(mut self, issuer: impl Into<String>) -> Self {
        self.issuers.push(issuer.into());
        self
    }

    /// Requires the current resource URL in `aud` in addition to any
    /// configured audience. The server can update the URL when mounting
    /// its routes. If the sender goes away the last URL stays in force.
    pub fn resource_audience(mut self, audience: watch::Receiver<String>) -> Self {
        self.resource_audience = Some(audience);
        self
    }

    /// Adds the named claim's permissions to the scopes before checking
    /// required scopes. Auth0 uses `permissions` alongside `scope` or
    /// `scp`, either as whitespace-separated text or a list.
    pub fn permissions_claim(mut self, claim: impl Into<String>) -> Self {
        self.permissions_claim = Some(claim.into());
        self
    }

    /// Adds an audience of which a token's `aud` must name at least one.
    /// With none, only a configured resource audience is checked.
    pub fn audience(mut self, audience: impl Into<String>) -> Self {
        self.audiences.push(audience.into());
        self
    }

    /// The one algorithm tokens must use.  The default is RS256.
    pub fn algorithm(mut self, algorithm: Algorithm) -> Self {
        self.algorithm = algorithm;
        self
    }

    /// The scopes every token must grant.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = scopes.into_iter().map(Into::into).collect();
        self
    }

    /// The server's public URL, such as `https://api.example.com`, which
    /// the resource URL in protected resource metadata is built from.
    pub fn base_url(mut self, url: impl Into<String>) -> Self {
        self.urls.base_url = Some(url.into());
        self
    }

    /// The public base URL of the resource, when it differs from
    /// [`base_url`](Self::base_url).  It does not set the audience.
    pub fn resource_base_url(mut self, url: impl Into<String>) -> Self {
        self.urls.resource_base_url = Some(url.into());
        self
    }

    /// Fetches the key set through [`ssrf::Fetcher`]: https only, no
    /// private or loopback address, no redirects, and at most 64 KiB.  Turn
    /// it on when the key set URL comes from untrusted input, such as a
    /// client metadata document.
    pub fn ssrf_safe(mut self, safe: bool) -> Self {
        self.ssrf_safe = safe;
        self
    }

    /// The client that fetches the key set, in place of one that follows
    /// no redirects.  [`timeout`](Self::timeout) bounds each fetch whatever
    /// the client's own timeouts.  It cannot be combined with
    /// [`ssrf_safe`](Self::ssrf_safe).
    pub fn http_client(mut self, client: reqwest::Client) -> Self {
        self.http_client = Some(client);
        self
    }

    /// How long a fetch of the key set may take before it fails, whatever
    /// the client: 10 seconds by default, as Python's.  With
    /// [`ssrf_safe`](Self::ssrf_safe) the SSRF-safe fetcher's limits apply
    /// instead: 10 seconds a read and 30 for the whole fetch, as Python's.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = Some(timeout);
        self
    }

    /// The least time between two fetches of the key set that a token with
    /// an unknown key ID causes, failed fetches included, so a flood of
    /// such tokens cannot become a flood of fetches.  The default is 30
    /// seconds; zero fetches on every unknown key ID.
    pub fn jwks_refresh_interval(mut self, interval: Duration) -> Self {
        self.refresh_interval = Some(interval);
        self
    }

    /// The verifier.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] for neither or both of a public key and a key set
    /// URL, an HS* algorithm with a key set or with a PEM public key, a
    /// key that does not parse, an HTTP client with SSRF protection, or a
    /// base URL that is not an http or https URL.
    pub fn build(self) -> Result<JwtVerifier, ConfigError> {
        self.urls.check()?;
        let algorithm = self.algorithm;
        let keys = match (self.public_key, self.jwks_uri, algorithm.jwk_type()) {
            (None, None, _) => {
                return Err(ConfigError::new(
                    "either a public key or a JWKS URI must be provided",
                ));
            }
            (Some(_), Some(_), _) => {
                return Err(ConfigError::new(
                    "provide either a public key or a JWKS URI, not both",
                ));
            }
            (Some(key), None, None) if looks_like_pem(&key) => {
                return Err(ConfigError::new(
                    "symmetric HS* algorithms require a shared secret, not a public key",
                ));
            }
            (Some(key), None, _) => {
                let parsed = static_key(algorithm, &key).map_err(|error| {
                    ConfigError::new(format!(
                        "the public key for {algorithm} does not parse: {error}"
                    ))
                })?;
                Keys::Static(parsed)
            }
            (None, Some(_), None) => {
                return Err(ConfigError::new(
                    "symmetric HS* algorithms cannot be used with a JWKS URI; configure a shared secret with public_key instead",
                ));
            }
            (None, Some(_), Some(_)) if self.ssrf_safe && self.http_client.is_some() => {
                return Err(ConfigError::new(
                    "an HTTP client cannot be used with SSRF protection, which needs its own hardened client",
                ));
            }
            (None, Some(uri), Some(jwk_type)) => {
                let timeout = self.timeout.unwrap_or(FETCH_TIMEOUT);
                let fetch = fetcher(self.ssrf_safe, self.http_client, timeout)?;
                let interval = self.refresh_interval.unwrap_or(REFRESH_INTERVAL);
                let cache = JwksCache::new(uri, jwk_type, interval, fetch);
                Keys::Jwks(Box::new(cache))
            }
        };
        if self.audiences.is_empty() && self.resource_audience.is_none() {
            tracing::warn!(
                "JwtVerifier has no audience, so it accepts tokens issued for any service; the MCP spec says a server MUST refuse tokens not issued for it"
            );
        }
        Ok(JwtVerifier {
            algorithm,
            keys,
            issuers: self.issuers,
            audiences: self.audiences,
            resource_audience: self.resource_audience,
            permissions_claim: self.permissions_claim,
            required_scopes: self.required_scopes,
            urls: self.urls,
        })
    }
}

fn fetcher(
    ssrf_safe: bool,
    client: Option<reqwest::Client>,
    timeout: Duration,
) -> Result<Fetch, ConfigError> {
    if ssrf_safe {
        let fetcher = ssrf::Fetcher::default()
            .max_size(MAX_SSRF_SIZE)
            .timeout(FETCH_TIMEOUT)
            .overall_timeout(SSRF_OVERALL_TIMEOUT);
        return Ok(Fetch::Ssrf(fetcher));
    }
    let client = match client {
        Some(client) => client,
        None => http_client(timeout)?,
    };
    Ok(Fetch::Client(client, timeout))
}

impl JwtVerifier {
    /// A builder for a verifier.
    pub fn builder() -> JwtVerifierBuilder {
        JwtVerifierBuilder::default()
    }

    async fn verify(&self, token: &str) -> Result<AccessToken, String> {
        let jws = Jws::parse(token)?;
        let alg = jws.header.get("alg");
        if alg.and_then(Value::as_str) != Some(self.algorithm.name()) {
            let alg = alg.map_or_else(String::new, Value::to_string);
            return Err(format!(
                "the token's algorithm {alg} is not {}",
                self.algorithm
            ));
        }
        let fetched;
        let key = match &self.keys {
            Keys::Static(key) => key,
            Keys::Jwks(cache) => {
                let kid = jws.header.get("kid").and_then(Value::as_str);
                fetched = cache.key(kid.unwrap_or_default()).await?;
                &fetched
            }
        };
        // The aws-lc-rs backend verifies directly, so the verifier works
        // whatever provider the application installs as jsonwebtoken's
        // process default, and installs none itself.
        let algorithm = self.algorithm.jsonwebtoken();
        let verifier = (aws_lc::DEFAULT_PROVIDER.verifier_factory)(&algorithm, key);
        let input = jws.signing_input.as_bytes();
        if !verifier.is_ok_and(|v| v.verify(input, &jws.signature).is_ok()) {
            return Err("the signature does not verify".to_owned());
        }
        let claims =
            object(&jws.payload).map_err(|e| format!("the claims are not a JSON object: {e}"))?;
        self.check(claims, token)
    }

    /// Applies Python's claim rules in Python's order.
    fn check(&self, claims: JsonObject, token: &str) -> Result<AccessToken, String> {
        let now = now();
        let exp = claims.get("exp").filter(|exp| !exp.is_null());
        if exp.is_some_and(|exp| python::number(exp).is_none_or(|exp| exp < now)) {
            return Err("the token has expired".to_owned());
        }
        let nbf = claims.get("nbf").filter(|nbf| !nbf.is_null());
        if nbf.is_some_and(|nbf| python::number(nbf).is_none_or(|nbf| nbf > now + NBF_SKEW)) {
            return Err("the token is not valid yet".to_owned());
        }
        let iss = claims.get("iss").and_then(Value::as_str);
        if !self.issuers.is_empty() && !iss.is_some_and(|iss| self.issuers.iter().any(|i| i == iss))
        {
            return Err(format!(
                "the issuer {:?} is not accepted",
                claims.get("iss")
            ));
        }
        if !self.audiences.is_empty() && !audience_matches(claims.get("aud"), &self.audiences) {
            return Err(format!(
                "the audience {:?} is not accepted",
                claims.get("aud")
            ));
        }
        if let Some(binding) = &self.resource_audience {
            let url = binding.borrow();
            if url.is_empty() || !audience_matches(claims.get("aud"), std::slice::from_ref(&*url)) {
                return Err("the token does not name this resource".to_owned());
            }
        }
        let mut scopes = scopes(&claims).ok_or("the token's scopes are not strings")?;
        match self
            .permissions_claim
            .as_ref()
            .and_then(|key| claims.get(key))
        {
            Some(Value::String(text)) => scopes.extend(python::split(text)),
            Some(Value::Array(items)) => scopes.extend(items.iter().filter_map(python::text)),
            _ => {}
        }
        if let Some(missing) = self.required_scopes.iter().find(|s| !scopes.contains(s)) {
            return Err(format!("the token lacks the required scope {missing:?}"));
        }
        let subject = match claims.get("sub") {
            None | Some(Value::Null) => None,
            Some(Value::String(sub)) => Some(sub.clone()),
            Some(_) => return Err("the token's sub is not a string".to_owned()),
        };
        let client_id = client_id(&claims)?;
        let mut verified = AccessToken::new(token, client_id, scopes);
        // A float is cut toward zero, as Python's int() cuts it.
        #[expect(
            clippy::cast_possible_truncation,
            reason = "the cast saturates, so an exp past i64 never expires, as in Python"
        )]
        let expires_at = exp.and_then(python::number).map(|exp| exp.trunc() as i64);
        verified.expires_at = expires_at;
        verified.subject = subject;
        verified.claims = claims;
        Ok(verified)
    }
}

impl AuthProvider for JwtVerifier {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        self.verify(token).await.map_err(VerifyError::Invalid)
    }

    fn required_scopes(&self) -> Vec<String> {
        self.required_scopes.clone()
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        self.urls.resource_url(mcp_path)
    }

    /// The issuers, one as a string or several sorted, and the key set URL,
    /// as Python describes a `JWTVerifier`.
    fn source_descriptor(&self) -> JsonObject {
        let mut descriptor = JsonObject::new();
        match &self.issuers[..] {
            [] => {}
            [issuer] => drop(descriptor.insert("issuer".into(), issuer.clone().into())),
            issuers => {
                let mut sorted = issuers.to_vec();
                sorted.sort();
                descriptor.insert("issuer".into(), sorted.into());
            }
        }
        if let Keys::Jwks(jwks) = &self.keys {
            descriptor.insert("jwks_uri".into(), jwks.uri().into());
        }
        descriptor
    }
}

/// The time now in seconds since the Unix epoch, with a fraction, as
/// Python's `time.time()` gives it.
pub(crate) fn now() -> f64 {
    let elapsed = SystemTime::now().duration_since(UNIX_EPOCH);
    elapsed.unwrap_or_default().as_secs_f64()
}

/// Whether `aud`, a string or a list, names one of the accepted audiences.
fn audience_matches(aud: Option<&Value>, accepted: &[String]) -> bool {
    let named = |value: &Value| {
        value
            .as_str()
            .is_some_and(|s| accepted.iter().any(|a| a == s))
    };
    match aud {
        Some(Value::Array(items)) => items.iter().any(named),
        Some(other) => named(other),
        None => false,
    }
}

/// The `scope` claim, or else `scp`, each a space-separated string or a
/// list of strings, and `None` when the list holds anything else.  A claim
/// of another type is skipped, as Python skips it.
fn scopes(claims: &JsonObject) -> Option<Vec<String>> {
    for name in ["scope", "scp"] {
        match claims.get(name) {
            Some(Value::String(scope)) => return Some(python::split(scope)),
            Some(Value::Array(items)) => {
                let strings = items.iter().map(|item| item.as_str().map(str::to_owned));
                return strings.collect();
            }
            _ => {}
        }
    }
    Some(Vec::new())
}

/// The first of `client_id`, `azp`, and `sub` that Python counts as true,
/// written as Python's `str` writes it, or `unknown`.
fn client_id(claims: &JsonObject) -> Result<String, String> {
    let found = ["client_id", "azp", "sub"].into_iter().find_map(|name| {
        let value = claims.get(name).filter(|value| python::truthy(value))?;
        Some(
            python::text(value).ok_or_else(|| format!("the token's {name} is a list or an object")),
        )
    });
    found.unwrap_or_else(|| Ok("unknown".to_owned()))
}
