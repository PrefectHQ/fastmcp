//! SEP-990 identity assertions at an [`OAuthProxy`](super::OAuthProxy):
//! Python `FastMCP`'s `IdentityAssertion` and the proxy's
//! `exchange_identity_assertion`.  A client presents an ID-JAG, a JWT in
//! which an enterprise identity provider asserts a person's identity to
//! this server, with the RFC 7523 JWT bearer grant, and the proxy issues a
//! short-lived access token for that person, with no refresh token.

use std::{
    collections::HashMap,
    sync::Arc,
    time::{Duration, SystemTime},
};

use base64::{Engine as _, engine::general_purpose::URL_SAFE_NO_PAD};
use fastmcp::{
    AccessToken,
    auth::AuthProvider as _,
    store::{Store as _, Ttl},
};
use fastmcp_auth::{Algorithm, JwtVerifier};
use serde_json::{Map, Value};
use tokio::sync::Mutex;

use super::{Core, exchange::routed, failed, py_time, token_urlsafe};
use crate::{
    ClientInfo, ConfigError, IdentityAssertionParams, ProviderError, TokenError, TokenErrorCode,
    TokenResponse,
    oidc::{DiscoveryOptions, OidcConfiguration},
    provider::sha256_hex,
    tokens::Grant,
};

/// The JOSE `typ` an ID-JAG must carry (SEP-990 section 5.1), which keeps
/// an ordinary ID token or access token from the same issuer from passing
/// as one.
const ID_JAG_TYPE: &str = "oauth-id-jag+jwt";
/// The longest an assertion may last, Python's, as RFC 7523 recommends
/// short-lived assertions.
const MAX_LIFETIME: f64 = 300.0;
/// How far ahead of this server's clock an assertion's `iat` may be.
const CLOCK_SKEW: f64 = 30.0;
/// How long after a failed discovery of an issuer's keys the proxy refuses
/// that issuer's assertions without trying again: discovery runs before
/// the signature is checked, so an attacker could otherwise make each
/// request fetch.
const DISCOVERY_BACKOFF: Duration = Duration::from_secs(30);
/// The lifetime of an access token issued for an ID-JAG, Python's.
const DEFAULT_TOKEN_EXPIRY: Duration = Duration::from_secs(300);

/// The `fastmcp_grant` of an access token issued for an ID-JAG, Python's.
/// Such a token carries its subject and names no upstream grant.
pub(crate) const ID_JAG_GRANT: &str = "id_jag";
/// The collections of accepted ID-JAG `jti`s, and of revoked tokens issued
/// for one.
pub(crate) const JTIS: &str = "mcp-id-jag-jtis";
pub(crate) const REVOKED: &str = "mcp-revoked-id-jag-tokens";

/// Configures an [`OAuthProxy`](super::OAuthProxy) to accept SEP-990
/// identity assertions: an ID-JAG, a JWT in which an enterprise identity
/// provider such as Okta or Entra asserts a person's identity to this
/// server, which a client presents with the RFC 7523 JWT bearer grant.  The
/// proxy checks the assertion and issues a short-lived access token for
/// the person it names, with no refresh token.  It is Python `FastMCP`'s
/// `IdentityAssertion`, in beta there too.
///
/// ```
/// use fastmcp_oauth::IdentityAssertion;
///
/// let assertions = IdentityAssertion::new(["https://acme.okta.com"])
///     .required_scopes(["notes:read"])
///     .public_clients(true);
/// # drop(assertions);
/// ```
#[derive(Clone, Debug)]
#[must_use]
pub struct IdentityAssertion {
    trusted_issuers: Vec<String>,
    jwks_uris: HashMap<String, String>,
    audience: Option<String>,
    required_scopes: Vec<String>,
    algorithm: Algorithm,
    algorithms: HashMap<String, Algorithm>,
    access_token_expiry: Option<Duration>,
    public_clients: bool,
    http_client: Option<reqwest::Client>,
}

impl IdentityAssertion {
    /// Accepts assertions whose `iss` is one of `trusted_issuers`, compared
    /// exactly.  Each issuer's keys come from its JWKS, which is found
    /// through its `OpenID` Connect discovery document unless
    /// [`jwks_uri`](Self::jwks_uri) names it.
    pub fn new<S: Into<String>>(trusted_issuers: impl IntoIterator<Item = S>) -> Self {
        Self {
            trusted_issuers: trusted_issuers.into_iter().map(Into::into).collect(),
            jwks_uris: HashMap::new(),
            audience: None,
            required_scopes: Vec::new(),
            algorithm: Algorithm::RS256,
            algorithms: HashMap::new(),
            access_token_expiry: None,
            public_clients: false,
            http_client: None,
        }
    }

    /// The JWKS of `issuer`, for an issuer that publishes no discovery
    /// document.
    pub fn jwks_uri(mut self, issuer: impl Into<String>, uri: impl Into<String>) -> Self {
        self.jwks_uris.insert(issuer.into(), uri.into());
        self
    }

    /// The `aud` an assertion must name.  By default it is the proxy's
    /// issuer, with or without a trailing slash, which is where SEP-990
    /// says it points.
    pub fn audience(mut self, audience: impl Into<String>) -> Self {
        self.audience = Some(audience.into());
        self
    }

    /// Scopes the assertion must grant, in its `scope` or `scp` claim.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = scopes.into_iter().map(Into::into).collect();
        self
    }

    /// The algorithm the issuers sign with, RS256 by default.  It must be
    /// asymmetric, since the keys come from the issuers' JWKS.
    pub fn algorithm(mut self, algorithm: Algorithm) -> Self {
        self.algorithm = algorithm;
        self
    }

    /// The algorithm `issuer` signs with, in place of
    /// [`algorithm`](Self::algorithm).
    pub fn issuer_algorithm(mut self, issuer: impl Into<String>, algorithm: Algorithm) -> Self {
        self.algorithms.insert(issuer.into(), algorithm);
        self
    }

    /// The lifetime of the access tokens issued for assertions, five
    /// minutes by default.
    pub fn access_token_expiry(mut self, expiry: Duration) -> Self {
        self.access_token_expiry = Some(expiry);
        self
    }

    /// Accepts assertions from public clients, which every client
    /// registered with the proxy is.  SEP-990 allows only confidential
    /// clients: anyone can present a public client's ID, so whoever holds a
    /// stolen assertion could redeem it.  Python `FastMCP` accepts them.
    pub fn public_clients(mut self, enabled: bool) -> Self {
        self.public_clients = enabled;
        self
    }

    /// Whether public clients may present assertions.
    pub(crate) fn allows_public_clients(&self) -> bool {
        self.public_clients
    }

    /// Fetches discovery documents and key sets with `client`, in place of
    /// one that follows no redirects.
    pub fn http_client(mut self, client: reqwest::Client) -> Self {
        self.http_client = Some(client);
        self
    }

    /// Refuses a configuration the proxy cannot use.
    pub(crate) fn check(&self) -> Result<(), ConfigError> {
        if self.trusted_issuers.is_empty() {
            return Err(ConfigError::new(
                "identity assertion needs at least one trusted issuer",
            ));
        }
        if self.trusted_issuers.iter().any(|i| i.trim().is_empty()) {
            return Err(ConfigError::new(
                "identity assertion's trusted issuers must not be blank",
            ));
        }
        if self.access_token_expiry.is_some_and(|e| e.is_zero()) {
            return Err(ConfigError::new(
                "identity assertion's access token expiry must be positive",
            ));
        }
        let symmetric =
            |a: &Algorithm| matches!(a, Algorithm::HS256 | Algorithm::HS384 | Algorithm::HS512);
        if let Some(algorithm) = std::iter::once(&self.algorithm)
            .chain(self.algorithms.values())
            .find(|a| symmetric(a))
        {
            return Err(ConfigError::new(format!(
                "identity assertion cannot use {algorithm}: trusted issuers are verified with their JWKS, so the algorithm must be asymmetric"
            )));
        }
        Ok(())
    }
}

/// Checks ID-JAGs, Python `FastMCP`'s `IdentityAssertionValidator`: a
/// [`JwtVerifier`] per issuer checks the signature, issuer, audience, and
/// expiry, and the validator adds SEP-990's `typ`, a subject, the binding
/// to the client and the server, and a `jti` that is not replayed.
#[derive(Debug)]
pub(crate) struct AssertionValidator {
    config: IdentityAssertion,
    issuers: HashMap<String, Mutex<IssuerState>>,
}

/// A trusted issuer's verifier, built once its keys are known, and when
/// its last discovery failed.  The lock serializes discovery per issuer.
#[derive(Debug, Default)]
struct IssuerState {
    verifier: Option<Arc<JwtVerifier>>,
    failed_at: Option<SystemTime>,
}

/// Why an issuer's verifier could not be built: its discovery document, or
/// the verifier itself.
type BuildError = Box<dyn std::error::Error + Send + Sync>;

/// Why an assertion is refused, which is logged and never sent.
struct Refused(String);

/// How validating an assertion ends when it does not pass.
enum Invalid {
    Refused(Refused),
    Failed(ProviderError),
}

impl From<Refused> for Invalid {
    fn from(refused: Refused) -> Self {
        Self::Refused(refused)
    }
}

fn refuse(reason: impl Into<String>) -> Refused {
    Refused(reason.into())
}

impl AssertionValidator {
    pub(crate) fn new(config: IdentityAssertion) -> Self {
        let issuers = config
            .trusted_issuers
            .iter()
            .map(|issuer| (issuer.clone(), Mutex::default()))
            .collect();
        Self { config, issuers }
    }

    /// The audiences an assertion may name: the configured one, or the
    /// authorization server's issuer, with or without a trailing slash,
    /// since an identity provider may copy it either way.
    fn audiences(&self, server_issuer: &str) -> Vec<String> {
        if let Some(audience) = &self.config.audience {
            return vec![audience.clone()];
        }
        let base = server_issuer.trim_end_matches('/');
        vec![base.to_owned(), format!("{base}/")]
    }

    /// The verifier for `issuer`, discovering its keys the first time.
    /// After a failed discovery the issuer is refused for
    /// [`DISCOVERY_BACKOFF`] without another fetch.  A request that stops
    /// waiting during a discovery records no failure, so a client that
    /// hangs up cannot put a trusted issuer in backoff for every client.
    async fn verifier(
        &self,
        core: &Core,
        issuer: &str,
        state: &Mutex<IssuerState>,
    ) -> Result<Arc<JwtVerifier>, Refused> {
        let mut state = state.lock().await;
        if let Some(verifier) = &state.verifier {
            return Ok(verifier.clone());
        }
        let now = core.now();
        if state.failed_at.is_some_and(|failed| {
            now.duration_since(failed).unwrap_or_default() < DISCOVERY_BACKOFF
        }) {
            return Err(refuse(format!(
                "OIDC discovery for issuer {issuer:?} recently failed; backing off"
            )));
        }
        match self.build_verifier(core, issuer).await {
            Ok(verifier) => {
                let verifier = Arc::new(verifier);
                state.verifier = Some(verifier.clone());
                Ok(verifier)
            }
            Err(error) => {
                state.failed_at = Some(now);
                Err(refuse(format!("issuer {issuer:?}: {error}")))
            }
        }
    }

    async fn build_verifier(&self, core: &Core, issuer: &str) -> Result<JwtVerifier, BuildError> {
        let config = &self.config;
        let jwks_uri = if let Some(uri) = config.jwks_uris.get(issuer) {
            uri.clone()
        } else {
            let url = format!(
                "{}/.well-known/openid-configuration",
                issuer.trim_end_matches('/')
            );
            let mut options = DiscoveryOptions::new();
            if let Some(client) = &config.http_client {
                options = options.http_client(client.clone());
            }
            let document = OidcConfiguration::fetch(&url, &options).await?;
            document.jwks_uri.unwrap_or_default()
        };
        let algorithm = config
            .algorithms
            .get(issuer)
            .copied()
            .unwrap_or(config.algorithm);
        let mut builder = JwtVerifier::builder()
            .jwks_uri(jwks_uri)
            .issuer(issuer)
            .algorithm(algorithm);
        for audience in self.audiences(core.server_issuer()) {
            builder = builder.audience(audience);
        }
        if let Some(client) = &config.http_client {
            builder = builder.http_client(client.clone());
        }
        // The configuration was checked when the proxy was built, so this
        // fails only if the verifier gains a rule the check does not know.
        Ok(builder.build()?)
    }

    /// Checks an assertion that `client_id` presents to the server whose
    /// MCP endpoint is `resource`, and returns its claims.  The client and
    /// resource bindings are checked before the `jti` is recorded, so an
    /// assertion presented by the wrong client is refused without spending
    /// it for the right one.  The `jti` is recorded with
    /// [`Store::put_if_absent`](fastmcp::store::Store::put_if_absent), so of
    /// several requests that present one assertion at once, on one replica
    /// or many, only one is accepted.
    async fn validate(
        &self,
        core: &Core,
        assertion: &str,
        client_id: &str,
        resource: &str,
    ) -> Result<Map<String, Value>, Invalid> {
        let (header, payload) =
            decode_parts(assertion).ok_or_else(|| refuse("malformed assertion"))?;
        if header.get("typ").and_then(Value::as_str) != Some(ID_JAG_TYPE) {
            return Err(refuse(format!("assertion typ must be {ID_JAG_TYPE:?}")).into());
        }
        let iss = payload
            .get("iss")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let state = self
            .issuers
            .get(iss)
            .ok_or_else(|| refuse(format!("untrusted assertion issuer {iss:?}")))?;
        let jwt = self.verifier(core, iss, state).await?;
        let checked = jwt
            .verify_token(assertion)
            .await
            .map_err(|error| refuse(format!("signature, issuer, audience, or expiry: {error}")))?;
        let claims = checked.claims;
        let exp = check_times(&claims, core.py_now())?;
        if claims
            .get("sub")
            .and_then(Value::as_str)
            .is_none_or(str::is_empty)
        {
            return Err(refuse("assertion must include sub claim").into());
        }
        let granted = assertion_scopes(&claims);
        if let Some(missing) = self
            .config
            .required_scopes
            .iter()
            .find(|s| !granted.contains(s))
        {
            return Err(refuse(format!("assertion missing required scope {missing:?}")).into());
        }
        let text = |name: &str| claims.get(name).and_then(Value::as_str).unwrap_or_default();
        if text("client_id").is_empty() || text("client_id") != client_id {
            return Err(refuse(format!(
                "assertion client_id {:?} does not match authenticated client {client_id:?}",
                text("client_id")
            ))
            .into());
        }
        let claimed = text("resource");
        if claimed.is_empty() || claimed.trim_end_matches('/') != resource.trim_end_matches('/') {
            return Err(refuse(format!(
                "assertion resource {claimed:?} does not match this server {resource:?}"
            ))
            .into());
        }
        let jti = text("jti");
        if jti.is_empty() {
            return Err(refuse("assertion must include a string jti claim").into());
        }
        // A long jti does not make a long key.
        let key = sha256_hex(&format!("{iss}\0{jti}"));
        let left = Duration::from_secs_f64((exp - core.py_now()).max(1.0));
        let record = Map::from_iter([("expires_at".to_owned(), Value::from(exp))]);
        let recorded = core
            .records
            .store
            .put_if_absent(JTIS, &key, record, Ttl::After(left))
            .await
            .map_err(|error| Invalid::Failed(failed(error)))?;
        if !recorded {
            return Err(
                refuse(format!("Assertion replay detected: jti {jti} already used")).into(),
            );
        }
        tracing::debug!(subject = text("sub"), issuer = iss, "ID-JAG validated");
        Ok(claims)
    }
}

/// Checks an assertion's `exp` and `iat` on the proxy's clock, and returns
/// `exp`.  The verifier has already checked `exp` on the system clock; the
/// proxy's clock also decides how long the `jti` is kept, so checking it
/// there too means a `jti` is never forgotten while its assertion is still
/// accepted.
fn check_times(claims: &Map<String, Value>, now: f64) -> Result<f64, Refused> {
    let time = |name: &str| match claims.get(name) {
        None => Ok(None),
        Some(value) => value
            .as_f64()
            .map(Some)
            .ok_or_else(|| refuse(format!("assertion {name} claim must be a number"))),
    };
    let (exp, iat) = (time("exp")?, time("iat")?);
    let Some(exp) = exp else {
        return Err(refuse("assertion must include exp claim"));
    };
    match iat {
        _ if exp <= now => Err(refuse("assertion has expired")),
        Some(iat) if iat > now + CLOCK_SKEW => Err(refuse("assertion iat is in the future")),
        Some(iat) if exp - iat > MAX_LIFETIME => Err(refuse(format!(
            "assertion lifetime too long (max {MAX_LIFETIME}s)"
        ))),
        None if exp > now + MAX_LIFETIME => Err(refuse(format!(
            "assertion exp too far in future (max {MAX_LIFETIME}s)"
        ))),
        _ => Ok(exp),
    }
}

/// The header and payload of a compact JWT, unchecked, so the validator
/// can read `typ` and `iss` before it fetches any keys.  Both must be JSON
/// objects.
fn decode_parts(token: &str) -> Option<(Map<String, Value>, Map<String, Value>)> {
    let mut parts = token.split('.');
    let (header, payload, _, None) = (parts.next()?, parts.next()?, parts.next()?, parts.next())
    else {
        return None;
    };
    let object = |part: &str| {
        let bytes = URL_SAFE_NO_PAD.decode(part.trim_end_matches('=')).ok()?;
        serde_json::from_slice::<Map<String, Value>>(&bytes).ok()
    };
    Some((object(header)?, object(payload)?))
}

/// The scopes an assertion grants, from `scope`, or `scp` as a list or a
/// string.  The verifier has refused a list that holds anything but
/// strings.
fn assertion_scopes(claims: &Map<String, Value>) -> Vec<String> {
    let words = |text: &str| text.split_whitespace().map(str::to_owned).collect();
    if let Some(scope) = claims.get("scope").and_then(Value::as_str) {
        return words(scope);
    }
    match claims.get("scp") {
        Some(Value::Array(items)) => items
            .iter()
            .filter_map(Value::as_str)
            .map(str::to_owned)
            .collect(),
        Some(Value::String(scp)) => words(scp),
        _ => Vec::new(),
    }
}

/// The proxy's validator.  The authorization server offers the grant only
/// when the proxy has one, so a request without it never gets here.
fn accepting(validator: Option<&AssertionValidator>) -> Result<&AssertionValidator, ProviderError> {
    validator.ok_or_else(|| {
        let description = "The JWT bearer grant is not supported by this authorization server";
        TokenError::new(TokenErrorCode::UnsupportedGrantType, description).into()
    })
}

impl Core {
    /// Issues a short-lived access token for the person an ID-JAG names,
    /// Python `FastMCP`'s `exchange_identity_assertion`.  The token carries
    /// the subject itself and names no upstream grant, and there is no
    /// refresh token: the client presents a fresh assertion.
    ///
    /// The scopes are the assertion's, limited to the proxy's valid scopes
    /// when it has them, since a trusted issuer still cannot grant a scope
    /// the proxy does not offer.  A scope in the request is not covered by
    /// the assertion's signature, so it can only narrow them, and never
    /// drops a required scope.
    pub(super) async fn exchange_identity_assertion(
        &self,
        client: &ClientInfo,
        params: IdentityAssertionParams,
    ) -> Result<TokenResponse, ProviderError> {
        let validator = accepting(self.assertions.as_ref())?;
        let issuer = routed(self.jwt())?;
        let resource = params.resource.as_deref().unwrap_or(&issuer.audience);
        let checked = validator
            .validate(self, &params.assertion, &client.client_id, resource)
            .await;
        let claims = match checked {
            Ok(claims) => claims,
            Err(Invalid::Refused(Refused(reason))) => {
                tracing::info!(%reason, "ID-JAG rejected");
                let description = "Invalid identity assertion";
                return Err(TokenError::new(TokenErrorCode::InvalidGrant, description).into());
            }
            Err(Invalid::Failed(error)) => return Err(error),
        };
        let config = &validator.config;
        let mut granted = assertion_scopes(&claims);
        if let Some(valid) = &self.settings.valid_scopes {
            granted.retain(|s| valid.contains(s));
        }
        if let Some(requested) = params.scopes.filter(|s| !s.is_empty()) {
            granted.retain(|s| config.required_scopes.contains(s) || requested.contains(s));
        }
        let expiry = config.access_token_expiry.unwrap_or(DEFAULT_TOKEN_EXPIRY);
        let expires_in = i64::try_from(expiry.as_secs()).unwrap_or(i64::MAX);
        let text = |name: &str| claims.get(name).and_then(Value::as_str).unwrap_or_default();
        let jti = token_urlsafe::<32>();
        let grant = Grant {
            client_id: &client.client_id,
            scopes: &granted,
            jti: &jti,
            expires_in,
            upstream_claims: None,
        };
        let extra = [
            ("sub", text("sub")),
            ("fastmcp_grant", ID_JAG_GRANT),
            ("assertion_iss", text("iss")),
        ];
        let token = issuer.access_token_with(&grant, &extra);
        self.renew_registration(&client.client_id).await?;
        let mut tokens = TokenResponse::bearer(token);
        tokens.expires_in = Some(expires_in);
        tokens.scope = Some(granted.join(" "));
        Ok(tokens)
    }

    /// The access token an ID-JAG was exchanged for, verified from its own
    /// claims, unless it was revoked.  A proxy that no longer accepts
    /// assertions refuses it.
    pub(super) async fn identity_token(
        &self,
        token: &str,
        claims: Map<String, Value>,
        resource: &str,
    ) -> Result<Option<AccessToken>, ProviderError> {
        if self.assertions.is_none() {
            tracing::warn!("Rejected ID-JAG token: identity assertion is not configured");
            return Ok(None);
        }
        let text = |name: &str| claims.get(name).and_then(Value::as_str).unwrap_or_default();
        let revoked = self.records.store.get(REVOKED, text("jti")).await;
        if revoked.map_err(failed)?.is_some() {
            return Ok(None);
        }
        let scopes = text("scope").split_whitespace().map(str::to_owned);
        let mut verified = AccessToken::new(token, text("client_id"), scopes.collect::<Vec<_>>());
        verified.expires_at = claims.get("exp").and_then(Value::as_i64);
        verified.resource = Some(resource.to_owned());
        verified.subject = Some(text("sub").to_owned());
        verified.claims = claims;
        Ok(Some(verified))
    }

    /// Records an access token issued for an ID-JAG as revoked until it
    /// expires.  Its identity provider never saw it, so there is nothing to
    /// revoke upstream.  Python keeps the record in its process; the store
    /// shares it with every replica.
    pub(super) async fn revoke_identity_token(
        &self,
        claims: &Map<String, Value>,
    ) -> Result<(), ProviderError> {
        let jti = claims
            .get("jti")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let exp = claims
            .get("exp")
            .and_then(Value::as_f64)
            .unwrap_or_default();
        let left = Duration::from_secs_f64((exp - py_time(self.now())).max(1.0));
        let record = Map::from_iter([("expires_at".to_owned(), Value::from(exp))]);
        self.records
            .store
            .put(REVOKED, jti, record, Ttl::After(left))
            .await
            .map_err(failed)
    }
}

#[cfg(test)]
mod tests {
    use super::accepting;

    #[test]
    fn a_proxy_without_a_validator_does_not_support_the_grant() {
        let refused = accepting(None).unwrap_err();
        assert_eq!(
            refused.to_string(),
            "token request refused: unsupported_grant_type"
        );
    }
}
