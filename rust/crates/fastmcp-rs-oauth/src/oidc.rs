//! An [`OAuthProxy`] for an OIDC provider,
//! configured from the provider's discovery document: Python `FastMCP`'s
//! `OIDCProxy`.
//!
//! ```no_run
//! use fastmcp_oauth::{Consent, OidcProxyBuilder};
//! use fastmcp::store::MemoryStore;
//!
//! # async fn run() -> Result<(), fastmcp_oauth::ConfigError> {
//! let proxy = OidcProxyBuilder::new(
//!     "https://accounts.example.com/.well-known/openid-configuration",
//!     "upstream-client-id",
//!     "https://mcp.example.com",
//! )
//! .audience("https://api.example.com")
//! .discover()
//! .await?
//! .upstream_client_secret("upstream-client-secret")
//! .allowed_client_redirect_uris(["http://localhost:*"])
//! .consent(Consent::External)
//! .store(MemoryStore::new())
//! .build()?;
//! # Ok(())
//! # }
//! ```

use std::{
    collections::HashMap,
    sync::{Arc, Mutex, OnceLock, PoisonError},
    time::{Duration, SystemTime},
};

use fastmcp::{
    auth::{AuthProvider, DynAuthProvider},
    store::{Clock, SystemClock},
};
use fastmcp_auth::{Algorithm, JwtVerifier};
use serde::{Deserialize, Serialize};

use crate::{ConfigError, OAuthProxy, OAuthProxyBuilder};

/// An OIDC discovery document (OIDC Discovery 1.0
/// section 3, and RFC 8414 section 2): the members a proxy reads.  It is
/// Python `FastMCP`'s `OIDCConfiguration`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct OidcConfiguration {
    /// The issuer, which the tokens name as `iss`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub issuer: Option<String>,
    /// The authorization endpoint.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub authorization_endpoint: Option<String>,
    /// The token endpoint.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub token_endpoint: Option<String>,
    /// The `UserInfo` endpoint.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub userinfo_endpoint: Option<String>,
    /// The URL of the key set the tokens are signed with.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub jwks_uri: Option<String>,
    /// The dynamic client registration endpoint.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub registration_endpoint: Option<String>,
    /// The RFC 7009 revocation endpoint.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub revocation_endpoint: Option<String>,
    /// The RFC 7662 introspection endpoint.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub introspection_endpoint: Option<String>,
    /// Documentation for developers.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub service_documentation: Option<String>,
    /// The scopes the provider supports.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scopes_supported: Option<Vec<String>>,
    /// The response types the provider supports.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub response_types_supported: Option<Vec<String>>,
    /// The grant types the provider supports.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub grant_types_supported: Option<Vec<String>>,
    /// The subject identifier types the provider supports.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub subject_types_supported: Option<Vec<String>>,
    /// The algorithms the provider signs ID tokens with.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id_token_signing_alg_values_supported: Option<Vec<String>>,
    /// How clients may authenticate to the token endpoint.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub token_endpoint_auth_methods_supported: Option<Vec<String>>,
    /// The PKCE code challenge methods the provider supports.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub code_challenge_methods_supported: Option<Vec<String>>,
}

impl OidcConfiguration {
    /// Python `FastMCP`'s strict rules: the issuer and the authorization,
    /// token, and JWKS endpoints are http or https URLs, and the response
    /// types, subject types, and ID token signing algorithms are given.
    fn check(&self) -> Result<(), ConfigError> {
        for (name, value) in [
            ("issuer", &self.issuer),
            ("authorization_endpoint", &self.authorization_endpoint),
            ("token_endpoint", &self.token_endpoint),
            ("jwks_uri", &self.jwks_uri),
        ] {
            let Some(value) = value.as_deref().filter(|v| !v.is_empty()) else {
                return Err(missing(name));
            };
            let parsed = url::Url::parse(value);
            if !parsed.is_ok_and(|url| matches!(url.scheme(), "http" | "https") && url.has_host()) {
                return Err(ConfigError::new(format!(
                    "Invalid URL for configuration metadata: {name}"
                )));
            }
        }
        for (name, values) in [
            ("response_types_supported", &self.response_types_supported),
            ("subject_types_supported", &self.subject_types_supported),
            (
                "id_token_signing_alg_values_supported",
                &self.id_token_signing_alg_values_supported,
            ),
        ] {
            if values.as_ref().is_none_or(Vec::is_empty) {
                return Err(missing(name));
            }
        }
        Ok(())
    }
}

fn missing(name: &str) -> ConfigError {
    ConfigError::new(format!("Missing required configuration metadata: {name}"))
}

/// How long a document that passed is served from the cache, which every
/// proxy in a process shares, and for how many URLs: Python `FastMCP`'s
/// bounds.
const CACHE_TTL: Duration = Duration::from_mins(5);
const CACHE_MAX_SIZE: usize = 128;
/// Bounds the discovery request, so a slow issuer cannot hold up a
/// server's start.
const DEFAULT_TIMEOUT: Duration = Duration::from_secs(10);
/// Caps the discovery document, so a hostile issuer cannot exhaust
/// memory.  Real documents are a few kilobytes.
const MAX_DOCUMENT: usize = 1 << 20;

/// A discovery: the URL, whether the strict checks applied, and whether
/// the issuer check applied, so a document accepted without a check is
/// never served to a discovery that asked for it.  Python's key also has
/// the timeout, which does not change the document.
type CacheKey = (String, bool, bool);

/// Documents that discovery fetched and checked, so that several proxies
/// for one issuer fetch it once.  A failed discovery is not kept.
#[derive(Default)]
struct Cache {
    entries: HashMap<CacheKey, CacheEntry>,
    uses: u64,
}

struct CacheEntry {
    expires: SystemTime,
    used: u64,
    document: OidcConfiguration,
}

impl Cache {
    fn get(&mut self, key: &CacheKey, now: SystemTime) -> Option<OidcConfiguration> {
        let entry = self.entries.get_mut(key)?;
        if entry.expires <= now {
            self.entries.remove(key);
            return None;
        }
        self.uses += 1;
        entry.used = self.uses;
        Some(entry.document.clone())
    }

    fn put(&mut self, key: CacheKey, document: OidcConfiguration, now: SystemTime) {
        self.uses += 1;
        let entry = CacheEntry {
            expires: now + CACHE_TTL,
            used: self.uses,
            document,
        };
        self.entries.insert(key, entry);
        if self.entries.len() > CACHE_MAX_SIZE {
            let oldest = self
                .entries
                .iter()
                .min_by_key(|(_, e)| e.used)
                .map(|(k, _)| k.clone());
            self.entries.remove(&oldest.unwrap_or_default());
        }
    }
}

/// The process's cache.
fn cache() -> &'static Mutex<Cache> {
    static CACHE: OnceLock<Mutex<Cache>> = OnceLock::new();
    CACHE.get_or_init(Mutex::default)
}

/// How [`OidcConfiguration::fetch`] fetches and checks a document.
#[derive(Clone, Debug, Default)]
#[must_use]
pub struct DiscoveryOptions {
    skip_strict_checks: bool,
    skip_issuer_check: bool,
    timeout: Option<Duration>,
    http_client: Option<reqwest::Client>,
    clock: Option<ClockRef>,
}

/// A clock with a `Debug` that prints nothing of it.
#[derive(Clone)]
struct ClockRef(Arc<dyn Clock>);

impl std::fmt::Debug for ClockRef {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Clock")
    }
}

impl DiscoveryOptions {
    /// Options that check the document strictly, with a 10-second timeout.
    pub fn new() -> Self {
        Self::default()
    }

    /// Accepts a document that lacks members OIDC Discovery
    /// requires, Python's `strict=False`.  A document's own `strict` member
    /// is ignored, where Python lets it turn the checks off.
    pub fn skip_strict_checks(mut self, skip: bool) -> Self {
        self.skip_strict_checks = skip;
        self
    }

    /// Accepts a document whose issuer is not the URL it was fetched from,
    /// which the strict checks otherwise refuse, and keeps the others.  Set
    /// it only for a provider whose document names an issuer that neither
    /// OIDC Discovery nor RFC 8414 would fetch it from, and whose
    /// host you trust to name its issuer.
    pub fn skip_issuer_check(mut self, skip: bool) -> Self {
        self.skip_issuer_check = skip;
        self
    }

    /// Bounds the request; 10 seconds by default.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = Some(timeout);
        self
    }

    /// Fetches the document, and the default verifier's keys, with
    /// `client`, in place of one that follows no redirects.
    pub fn http_client(mut self, client: reqwest::Client) -> Self {
        self.http_client = Some(client);
        self
    }

    /// Reads the time for the cache from `clock` instead of the system
    /// clock.
    pub fn clock(mut self, clock: impl Clock) -> Self {
        self.clock = Some(ClockRef(Arc::new(clock)));
        self
    }
}

impl OidcConfiguration {
    /// Fetches and checks the discovery document at `config_url`, such as
    /// `https://accounts.example.com/.well-known/openid-configuration`.  A
    /// document that passed is kept for five minutes, for up to 128 URLs,
    /// and served from there to later calls.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] when the document cannot be fetched, does not parse,
    /// or fails the checks.
    pub async fn fetch(config_url: &str, options: &DiscoveryOptions) -> Result<Self, ConfigError> {
        let now = || match &options.clock {
            Some(clock) => clock.0.now(),
            None => SystemClock.now(),
        };
        let key = (
            config_url.to_owned(),
            !options.skip_strict_checks,
            !options.skip_issuer_check,
        );
        let cached = cache()
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .get(&key, now());
        if let Some(document) = cached {
            return Ok(document);
        }
        let body = fetch_document(config_url, options).await?;
        let document: Self = serde_json::from_slice(&body).map_err(|error| {
            ConfigError::new(format!(
                "the OIDC configuration at {config_url} is not valid: {error}"
            ))
        })?;
        if !options.skip_strict_checks {
            document.check()?;
            if !options.skip_issuer_check {
                check_issuer(config_url, document.issuer.as_deref().unwrap_or_default())?;
            }
        }
        let mut cache = cache().lock().unwrap_or_else(PoisonError::into_inner);
        cache.put(key, document.clone(), now());
        Ok(document)
    }
}

/// GETs the document.
async fn fetch_document(
    config_url: &str,
    options: &DiscoveryOptions,
) -> Result<Vec<u8>, ConfigError> {
    let unable = |error: &dyn std::fmt::Display| {
        ConfigError::new(format!(
            "unable to get OIDC configuration for config url {config_url}: {error}"
        ))
    };
    let client = match &options.http_client {
        Some(client) => client.clone(),
        None => crate::upstream::no_redirects()?,
    };
    let request = client
        .get(config_url)
        .timeout(options.timeout.unwrap_or(DEFAULT_TIMEOUT));
    let request_failed = |error: reqwest::Error| unable(&error.without_url());
    let mut response = request.send().await.map_err(request_failed)?;
    // Python's raise_for_status refuses only statuses outside 2xx.
    let status = response.status();
    if !status.is_success() {
        return Err(unable(&format!("status {}", status.as_u16())));
    }
    let mut body = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(request_failed)? {
        body.extend_from_slice(&chunk);
        if body.len() > MAX_DOCUMENT {
            return Err(ConfigError::new(format!(
                "the OIDC configuration at {config_url} is larger than {MAX_DOCUMENT} bytes"
            )));
        }
    }
    Ok(body)
}

/// The well-known paths a discovery document is served under: OIDC
/// Discovery's, and RFC 8414's for authorization server metadata.
const DISCOVERY_PATH: &str = "/.well-known/openid-configuration";
const METADATA_PATH: &str = "/.well-known/oauth-authorization-server";

/// Refuses a document whose issuer is not one it could have been
/// discovered from at `config_url`, as OIDC Discovery 1.0
/// section 4.3 and RFC 8414 section 3.3 require, so a host cannot point the
/// proxy's verifier at another issuer's tokens.  Python does not check
/// this, so the check accepts each form a real provider uses:
///
/// - the issuer, less a slash that ends it, followed by either well-known
///   path, as OIDC Discovery appends it;
/// - the issuer's origin, either well-known path, and the issuer's path, as
///   RFC 8414 inserts it;
/// - an issuer whose path has a segment in braces, such as Azure's
///   `https://login.microsoftonline.com/{tenantid}/v2.0`, which a
///   multi-tenant document names, where any one segment of `config_url`
///   stands for it, such as `common` or `organizations`.
///
/// `config_url` is compared without its query or fragment.
fn check_issuer(config_url: &str, issuer: &str) -> Result<(), ConfigError> {
    let fetched = config_url.split(['?', '#']).next().unwrap_or_default();
    let fetched: Vec<&str> = fetched.split('/').collect();
    let base = issuer.strip_suffix('/').unwrap_or(issuer);
    let (origin, path) = base
        .find("://")
        .and_then(|scheme| base[scheme + 3..].find('/').map(|slash| scheme + 3 + slash))
        .map_or((base, ""), |at| base.split_at(at));
    for well_known in [DISCOVERY_PATH, METADATA_PATH] {
        for candidate in [
            format!("{base}{well_known}"),
            format!("{origin}{well_known}{path}"),
        ] {
            if matches_issuer_url(&candidate.split('/').collect::<Vec<_>>(), &fetched) {
                return Ok(());
            }
        }
    }
    Err(ConfigError::new(format!(
        "the OIDC configuration at {config_url} names the issuer {issuer:?}, but OIDC Discovery requires the issuer to be the URL the document was fetched from, less {DISCOVERY_PATH}; set skip_issuer_check to accept it"
    )))
}

/// Whether a path segment of `issuer` is a template in braces, such as
/// `{tenantid}`, which the issuer check lets stand for any one segment.
fn templated_issuer(issuer: &str) -> bool {
    issuer.split('/').skip(3).any(is_template)
}

/// Whether a path segment is a template in braces.
fn is_template(segment: &str) -> bool {
    segment.len() > 2 && segment.starts_with('{') && segment.ends_with('}')
}

/// Whether the URL split into `fetched` segments is `candidate`'s, where a
/// path segment of `candidate` in braces stands for any one segment that
/// is not empty.  Segments 0 to 2 are the scheme, the empty segment before
/// the host, and the host, which must match exactly.
fn matches_issuer_url(candidate: &[&str], fetched: &[&str]) -> bool {
    candidate.len() == fetched.len()
        && candidate
            .iter()
            .zip(fetched)
            .enumerate()
            .all(|(i, (segment, fetched))| {
                let templated = i > 2 && is_template(segment);
                segment == fetched || (templated && !fetched.is_empty())
            })
}

/// Configures an [`OAuthProxy`] for an OIDC provider from its
/// discovery document: Python `FastMCP`'s `OIDCProxy`.
/// [`discover`](Self::discover) fetches the document and returns the
/// proxy's builder with the provider's endpoints and a verifier of its
/// tokens, for the rest of the proxy's options.
#[must_use]
pub struct OidcProxyBuilder {
    config_url: String,
    client_id: String,
    base_url: String,
    discovery: DiscoveryOptions,
    audience: Option<String>,
    algorithm: Option<Algorithm>,
    required_scopes: Option<Vec<String>>,
    verify_id_token: bool,
    verifier: Option<DynAuthProvider>,
}

impl std::fmt::Debug for OidcProxyBuilder {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("OidcProxyBuilder")
            .field("config_url", &self.config_url)
            .field("client_id", &self.client_id)
            .field("base_url", &self.base_url)
            .finish_non_exhaustive()
    }
}

impl OidcProxyBuilder {
    /// A builder for a proxy in front of the provider whose discovery
    /// document is at `config_url`, where the proxy's OAuth app is
    /// `client_id`, with its own routes under `base_url`.
    pub fn new(
        config_url: impl Into<String>,
        client_id: impl Into<String>,
        base_url: impl Into<String>,
    ) -> Self {
        Self {
            config_url: config_url.into(),
            client_id: client_id.into(),
            base_url: base_url.into(),
            discovery: DiscoveryOptions::new(),
            audience: None,
            algorithm: None,
            required_scopes: None,
            verify_id_token: false,
            verifier: None,
        }
    }

    /// How the discovery document is fetched and checked.
    pub fn discovery(mut self, options: DiscoveryOptions) -> Self {
        self.discovery = options;
        self
    }

    /// The audience the provider's access tokens name.  It is sent as the
    /// `audience` parameter to the provider's authorization and token
    /// endpoints, and the default verifier checks it.
    pub fn audience(mut self, audience: impl Into<String>) -> Self {
        self.audience = Some(audience.into());
        self
    }

    /// The algorithm the default verifier accepts; RS256 by default.
    pub fn algorithm(mut self, algorithm: Algorithm) -> Self {
        self.algorithm = Some(algorithm);
        self
    }

    /// The scopes the default verifier requires.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// Verifies the provider's ID token in place of its access token, for a
    /// provider whose access tokens are opaque.  The default verifier then
    /// checks that the ID token's audience is the client ID, and the
    /// required scopes are checked against the upstream scopes.
    pub fn verify_id_token(mut self, verify: bool) -> Self {
        self.verify_id_token = verify;
        self
    }

    /// Verifies the provider's tokens with `verifier` in place of a
    /// [`JwtVerifier`] for the document's issuer and keys.  A provider
    /// with a templated issuer, such as Azure's multi-tenant
    /// `https://login.microsoftonline.com/{tenantid}/v2.0`, needs one: the
    /// default compares a token's `iss` with the template itself.
    pub fn verifier(mut self, verifier: impl AuthProvider) -> Self {
        self.verifier = Some(DynAuthProvider::new(verifier));
        self
    }

    /// Fetches the discovery document, and returns the proxy's builder
    /// with the provider's endpoints, its verifier, and the audience
    /// parameter set.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] when the document cannot be fetched or fails the
    /// checks, or an option is missing or conflicts with another.
    pub async fn discover(self) -> Result<OAuthProxyBuilder, ConfigError> {
        if self.config_url.is_empty() {
            return Err(ConfigError::new("Missing required config URL"));
        }
        if self.verifier.is_some() && self.algorithm.is_some() {
            return Err(ConfigError::new(
                "Cannot specify algorithm when providing a custom verifier",
            ));
        }
        if self.verifier.is_some() && self.required_scopes.is_some() {
            return Err(ConfigError::new(
                "Cannot specify required_scopes when providing a custom verifier",
            ));
        }
        let config = OidcConfiguration::fetch(&self.config_url, &self.discovery).await?;
        let (Some(authorization), Some(token)) = (
            config
                .authorization_endpoint
                .clone()
                .filter(|e| !e.is_empty()),
            config.token_endpoint.clone().filter(|e| !e.is_empty()),
        ) else {
            return Err(ConfigError::new("Missing required OIDC endpoints"));
        };
        let verifier = match self.verifier.clone() {
            Some(verifier) => verifier,
            None => DynAuthProvider::new(self.default_verifier(&config)?),
        };
        let mut proxy = OAuthProxy::builder(
            authorization,
            token,
            self.client_id,
            verifier,
            self.base_url,
        );
        if let Some(url) = config.revocation_endpoint.clone().filter(|e| !e.is_empty()) {
            proxy = proxy.upstream_revocation_endpoint(url);
        }
        if let Some(url) = config
            .service_documentation
            .clone()
            .filter(|e| !e.is_empty())
        {
            proxy = proxy.service_documentation_url(url);
        }
        if let Some(audience) = self.audience {
            proxy = proxy
                .extra_authorize_param("audience", audience.clone())
                .extra_token_param("audience", audience);
        }
        if self.verify_id_token {
            // The verifier checks no scopes, since an ID token has none, so
            // the required scopes are the proxy's own, checked against the
            // upstream scopes.
            proxy = proxy.id_token_verification();
            if let Some(scopes) = self.required_scopes {
                proxy = proxy.required_scopes(scopes);
            }
        }
        Ok(proxy.oidc_configuration(config))
    }

    /// The default verifier: the provider's JWTs, signed by its key set and
    /// naming its issuer.  An ID token's audience is the client ID (OIDC
    /// Core section 2) and it carries no scopes.
    fn default_verifier(&self, config: &OidcConfiguration) -> Result<JwtVerifier, ConfigError> {
        // An empty issuer would make the verifier accept exactly the tokens
        // that carry no iss claim.  Python's verifier checks for the issuer
        // "None" there, which no real provider's tokens name, so refusing
        // to build the proxy fails just as closed, and sooner.
        let Some(issuer) = config.issuer.clone().filter(|i| !i.is_empty()) else {
            return Err(ConfigError::new(
                "the OIDC configuration names no issuer to verify tokens against",
            ));
        };
        // A multi-tenant issuer, such as Azure's
        // https://login.microsoftonline.com/{tenantid}/v2.0, stands for every
        // tenant's issuer, and no token names the template itself, so this
        // verifier would refuse every token.  Accepting any tenant would let
        // any tenant's users in, so the application names the tenants.
        if templated_issuer(&issuer) {
            return Err(ConfigError::new(format!(
                "the OIDC configuration's issuer {issuer:?} stands for many tenants; give OidcProxyBuilder::verifier a verifier that names the issuers of the tenants to accept"
            )));
        }
        let mut builder = JwtVerifier::builder()
            .jwks_uri(config.jwks_uri.clone().unwrap_or_default())
            .issuer(issuer);
        if let Some(algorithm) = self.algorithm {
            builder = builder.algorithm(algorithm);
        }
        if let Some(client) = &self.discovery.http_client {
            builder = builder.http_client(client.clone());
        }
        if self.verify_id_token {
            builder = builder.audience(self.client_id.clone());
        } else {
            if let Some(audience) = &self.audience {
                builder = builder.audience(audience.clone());
            }
            if let Some(scopes) = &self.required_scopes {
                builder = builder.required_scopes(scopes.clone());
            }
        }
        builder
            .build()
            .map_err(|error| ConfigError::new(error.to_string()))
    }
}

#[cfg(test)]
mod tests {
    use std::time::{Duration, SystemTime};

    use rstest::rstest;

    use super::{CACHE_MAX_SIZE, CACHE_TTL, Cache, OidcConfiguration, check_issuer};

    #[rstest]
    #[case::discovery(
        "https://idp.example.com/.well-known/openid-configuration",
        "https://idp.example.com"
    )]
    #[case::trailing_slash(
        "https://idp.example.com/.well-known/openid-configuration",
        "https://idp.example.com/"
    )]
    #[case::discovery_with_path(
        "https://idp.example.com/tenant/.well-known/openid-configuration",
        "https://idp.example.com/tenant"
    )]
    #[case::rfc8414_inserted(
        "https://idp.example.com/.well-known/oauth-authorization-server/tenant",
        "https://idp.example.com/tenant"
    )]
    #[case::rfc8414_appended(
        "https://idp.example.com/tenant/.well-known/oauth-authorization-server",
        "https://idp.example.com/tenant"
    )]
    #[case::query_and_fragment(
        "https://idp.example.com/.well-known/openid-configuration?x=1#f",
        "https://idp.example.com"
    )]
    #[case::azure_template(
        "https://login.microsoftonline.com/common/v2.0/.well-known/openid-configuration",
        "https://login.microsoftonline.com/{tenantid}/v2.0"
    )]
    fn an_issuer_the_document_could_be_discovered_from_is_accepted(
        #[case] url: &str,
        #[case] issuer: &str,
    ) {
        assert!(check_issuer(url, issuer).is_ok());
    }

    #[rstest]
    #[case::other_host(
        "https://idp.example.com/.well-known/openid-configuration",
        "https://evil.example.com"
    )]
    #[case::other_path(
        "https://idp.example.com/a/.well-known/openid-configuration",
        "https://idp.example.com/b"
    )]
    #[case::template_host(
        "https://idp.example.com/.well-known/openid-configuration",
        "https://{host}"
    )]
    #[case::template_empty(
        "https://login.microsoftonline.com//v2.0/.well-known/openid-configuration",
        "https://login.microsoftonline.com/{tenantid}/v2.0"
    )]
    #[case::empty("https://idp.example.com/.well-known/openid-configuration", "")]
    fn another_issuer_is_refused(#[case] url: &str, #[case] issuer: &str) {
        assert!(check_issuer(url, issuer).is_err());
    }

    fn key(n: usize) -> (String, bool, bool) {
        (format!("https://idp{n}.example.com"), true, true)
    }

    #[test]
    fn the_least_recently_used_document_is_dropped_past_the_limit() {
        let now = SystemTime::UNIX_EPOCH;
        let mut cache = Cache::default();
        for n in 0..CACHE_MAX_SIZE {
            cache.put(key(n), OidcConfiguration::default(), now);
        }
        cache.get(&key(0), now);
        cache.put(key(CACHE_MAX_SIZE), OidcConfiguration::default(), now);

        assert_eq!(
            (
                cache.get(&key(0), now).is_some(),
                cache.get(&key(1), now).is_some()
            ),
            (true, false)
        );
    }

    #[test]
    fn a_document_expires_after_the_ttl() {
        let now = SystemTime::UNIX_EPOCH;
        let mut cache = Cache::default();
        cache.put(key(0), OidcConfiguration::default(), now);
        let later = now + CACHE_TTL;
        let before = now + CACHE_TTL - Duration::from_secs(1);

        assert_eq!(
            (
                cache.get(&key(0), before).is_some(),
                cache.get(&key(0), later).is_some()
            ),
            (true, false)
        );
    }
}
