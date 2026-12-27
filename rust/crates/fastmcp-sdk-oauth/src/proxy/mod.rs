//! [`OAuthProxy`]: an authorization server for MCP clients in front of an
//! upstream identity provider that has no dynamic client registration,
//! such as GitHub or Google.  It is Python `FastMCP`'s `OAuthProxy`.

mod backend;
mod callback;
mod clients;
mod consent;
mod exchange;
mod hooks;
pub(crate) use self::hooks::HookPanicked;
mod identity_assertion;
mod locks;
mod records;
mod revoke;
mod ui;
mod verify;

use std::{
    collections::HashMap,
    sync::{Arc, Mutex, OnceLock, PoisonError},
    time::{Duration, SystemTime, UNIX_EPOCH},
};

use base64::Engine as _;
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, AuthRoute, DynAuthProvider, VerifyError},
    store::{AnyStore, Clock, Store, SystemClock},
};
use rand::RngExt as _;

use self::{
    backend::ProxyBackend, consent::ConsentSettings, hooks::DynHooks,
    identity_assertion::AssertionValidator, locks::RefreshLocks, records::Collections,
};
pub use self::{
    consent::ConsentPage,
    hooks::{AuthorizeUrlBuilder, HookError, JsonObject, ProxyAuthorizer, ProxyHooks},
    identity_assertion::IdentityAssertion,
    records::{ProxyTransaction, UpstreamTokenSet},
};
use crate::{
    AuthorizationServer, ClientRegistrationOptions, ConfigError,
    cimd::CimdClientManager,
    keys::{KeySource, ServerKeys},
    oidc::OidcConfiguration,
    tokens::JwtIssuer,
    upstream::{UpstreamAuthMethod, UpstreamClient},
};

/// Whether an [`OAuthProxy`] asks the user to approve a client before it
/// sends them to the upstream provider: Python `FastMCP`'s
/// `require_authorization_consent`.
///
/// The consent page names the client and the redirect URI its code will
/// go to, and only the browser that approved can finish the flow.  It
/// protects against a confused deputy: without it, anyone who registers a
/// client can send a user a link through the proxy and receive a code for
/// that user, since the upstream provider's own consent screen names the
/// proxy's app, not the client, and skips itself for an app the user
/// approved before.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub enum Consent {
    /// Shows the consent page on every authorization, Python's `True` and
    /// its default.
    #[default]
    Required,
    /// Shows the consent page the first time a browser authorizes a client
    /// for a redirect URI and scopes, and remembers the decision in a
    /// signed cookie for a year, Python's `"remember"`.  A remembered
    /// decision applies only to a navigation from the proxy's own site, a
    /// sibling subdomain included, or one the user started; a link from
    /// another site gets the page again.
    Remember,
    /// Skips the consent page because something in front of the proxy
    /// asks the user which client they are approving, Python's
    /// `"external"`.  The upstream provider's own consent screen is not
    /// that: it names the proxy's app, not the MCP client or where its
    /// code goes.  The proxy cannot check that anything does.
    External,
    /// Skips the consent page, Python's `False`.  Use it only in
    /// development and tests.
    Disabled,
}

/// Python `FastMCP`'s lifetimes for what a proxy stores, in seconds.
const ACCESS_TOKEN_EXPIRY: i64 = 60 * 60;
const ACCESS_TOKEN_EXPIRY_NO_REFRESH: i64 = 365 * 24 * 60 * 60;
const REFRESH_TOKEN_EXPIRY: Duration = Duration::from_hours(365 * 24);
const CODE_EXPIRY: Duration = Duration::from_mins(5);
const TRANSACTION_EXPIRY: Duration = Duration::from_mins(15);
/// How long after a refresh token is rotated a second presentation of it
/// counts as a duplicate, such as two concurrent refreshes or a retry after
/// a lost response, and is only refused.  After it, a presentation is a
/// replay, and ends the grant (OAuth 2.1 section 4.3.1).
const REFRESH_REUSE_GRACE: f64 = 60.0;
/// The most a lifetime from an upstream token response, such as
/// `expires_in`, counts for, in seconds.  Ten years is past any real
/// token's, and keeps every TTL computed from one within what a store
/// accepts.
const MAX_UPSTREAM_LIFETIME: i64 = 10 * 365 * 24 * 60 * 60;

/// The path of the callback the upstream provider redirects to, which its
/// OAuth app must register.
const DEFAULT_REDIRECT_PATH: &str = "/auth/callback";

/// Builds an [`OAuthProxy`]; [`OAuthProxy::builder`] makes one.
#[must_use]
#[expect(
    clippy::struct_excessive_bools,
    reason = "each is one of Python's options"
)]
pub struct OAuthProxyBuilder {
    authorization_endpoint: String,
    token_endpoint: String,
    client_id: String,
    verifier: DynAuthProvider,
    base_url: String,
    client_secret: Option<String>,
    revocation_endpoint: Option<String>,
    auth_method: Option<UpstreamAuthMethod>,
    required_scopes: Option<Vec<String>>,
    resource_base_url: Option<String>,
    redirect_path: Option<String>,
    issuer_url: Option<String>,
    service_documentation_url: Option<String>,
    allowed_client_redirect_uris: Option<Vec<String>>,
    insecure_allow_any_client_redirect_uri: bool,
    valid_scopes: Option<Vec<String>>,
    forward_pkce: bool,
    forward_resource: bool,
    extra_authorize_params: Vec<(String, String)>,
    extra_token_params: Vec<(String, String)>,
    store: Option<AnyStore>,
    signing_key: Option<SigningKey>,
    consent: Consent,
    consent_page: ConsentPage,
    identity_assertion: Option<IdentityAssertion>,
    fallback_access_token_expiry: Option<Duration>,
    fallback_refresh_token_expiry: Option<Duration>,
    access_token_expiry: Option<Duration>,
    token_expiry_threshold: Duration,
    client_registration_ttl: Option<Duration>,
    cimd: Option<CimdClientManager>,
    cimd_enabled: bool,
    http_client: Option<reqwest::Client>,
    hooks: Arc<dyn DynHooks>,
    clock: Arc<dyn Clock>,
    verify_id_token: bool,
    oidc: Option<OidcConfiguration>,
}

/// A `jwt_signing_key` the application gives.
#[derive(Clone)]
enum SigningKey {
    Passphrase(String),
    Bytes(Vec<u8>),
}

impl std::fmt::Debug for OAuthProxyBuilder {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("OAuthProxyBuilder")
            .field("authorization_endpoint", &self.authorization_endpoint)
            .field("client_id", &self.client_id)
            .field("base_url", &self.base_url)
            .finish_non_exhaustive()
    }
}

impl OAuthProxyBuilder {
    /// Wrap the upstream verifier with additional token checks. A named
    /// provider can use the issuer, keys and scopes discovered by
    /// [`crate::OidcProxyBuilder`] and enforce provider-specific claims.
    pub fn map_verifier<V: AuthProvider>(
        mut self,
        wrap: impl FnOnce(DynAuthProvider) -> V,
    ) -> Self {
        self.verifier = DynAuthProvider::new(wrap(self.verifier));
        self
    }

    /// The proxy's client secret at the upstream provider.  Without one the
    /// proxy is a public client there, and needs a
    /// [`jwt_signing_key`](Self::jwt_signing_key).
    pub fn upstream_client_secret(mut self, secret: impl Into<String>) -> Self {
        self.client_secret = Some(secret.into());
        self
    }

    /// The upstream provider's RFC 7009 revocation endpoint.  With one, the
    /// proxy serves its own `/revoke`, and revokes upstream tokens there.
    pub fn upstream_revocation_endpoint(mut self, url: impl Into<String>) -> Self {
        self.revocation_endpoint = Some(url.into());
        self
    }

    /// How the proxy authenticates to the upstream token endpoint: by
    /// default `client_secret_basic` with a secret and `none` without.
    pub fn upstream_auth_method(mut self, method: UpstreamAuthMethod) -> Self {
        self.auth_method = Some(method);
        self
    }

    /// The scopes every MCP request's token must have, by default the
    /// verifier's.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// The public base URL of the MCP endpoint, when it is not the base
    /// URL.
    pub fn resource_base_url(mut self, url: impl Into<String>) -> Self {
        self.resource_base_url = Some(url.into());
        self
    }

    /// The path of the callback, under the base URL, that the upstream
    /// provider's OAuth app redirects to; `/auth/callback` by default.
    pub fn redirect_path(mut self, path: impl Into<String>) -> Self {
        self.redirect_path = Some(path.into());
        self
    }

    /// The issuer the metadata advertises; the base URL by default.
    pub fn issuer_url(mut self, url: impl Into<String>) -> Self {
        self.issuer_url = Some(url.into());
        self
    }

    /// The `service_documentation` the metadata advertises.
    pub fn service_documentation_url(mut self, url: impl Into<String>) -> Self {
        self.service_documentation_url = Some(url.into());
        self
    }

    /// Patterns, such as `http://localhost:*`, that an MCP client's redirect
    /// URIs must match.  An empty list allows none.  Without patterns, a
    /// registered client may use its registered redirect URIs, on any port
    /// of a loopback one, and the upstream client ID any redirect URI with a
    /// safe scheme, since the consent page shows the user where the code
    /// goes; an error at `/authorize` then answers the browser instead of
    /// redirecting to a URI nobody vouched for.  A proxy without a consent
    /// page cannot build without patterns unless
    /// [`insecure_allow_any_client_redirect_uri`](Self::insecure_allow_any_client_redirect_uri)
    /// is set.  A redirect URI with userinfo, such as
    /// `https://claude.ai@evil.example/cb`, is refused whatever the
    /// patterns.
    pub fn allowed_client_redirect_uris<S: Into<String>>(
        mut self,
        patterns: impl IntoIterator<Item = S>,
    ) -> Self {
        self.allowed_client_redirect_uris = Some(patterns.into_iter().map(Into::into).collect());
        self
    }

    /// Lets a proxy without a consent page, under [`Consent::External`] or
    /// [`Consent::Disabled`], run without
    /// [`allowed_client_redirect_uris`](Self::allowed_client_redirect_uris),
    /// so that any client may register any redirect URI with a safe scheme,
    /// and use its upstream client ID with any.  Then anyone can register a
    /// client that redirects to them, send a user signed in at the upstream
    /// provider a link to authorize it, and receive a code for that user.
    /// Set it only for local development and tests.  A proxy that shows the
    /// consent page does not need it, since there the user sees the
    /// redirect URI and approves it.
    pub fn insecure_allow_any_client_redirect_uri(mut self, allow: bool) -> Self {
        self.insecure_allow_any_client_redirect_uri = allow;
        self
    }

    /// The scopes clients may register and request, which the metadata
    /// advertises; by default the required scopes.
    pub fn valid_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.valid_scopes = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// Whether the proxy uses PKCE with the upstream provider; on by
    /// default.  Turn it off for a provider that does not support it.
    /// PKCE between the client and the proxy applies either way.
    pub fn forward_pkce(mut self, forward: bool) -> Self {
        self.forward_pkce = forward;
        self
    }

    /// Whether the proxy sends the RFC 8707 resource to the upstream
    /// provider; on by default.
    pub fn forward_resource(mut self, forward: bool) -> Self {
        self.forward_resource = forward;
        self
    }

    /// Sends `name` with `value` to the upstream authorization endpoint,
    /// such as Auth0's `audience`.
    pub fn extra_authorize_param(
        mut self,
        name: impl Into<String>,
        value: impl Into<String>,
    ) -> Self {
        set_param(&mut self.extra_authorize_params, name.into(), value.into());
        self
    }

    /// Sends `name` with `value` to the upstream token endpoint.
    pub fn extra_token_param(mut self, name: impl Into<String>, value: impl Into<String>) -> Self {
        set_param(&mut self.extra_token_params, name.into(), value.into());
        self
    }

    /// Keeps clients, transactions, codes, and tokens in `store`.  Several
    /// replicas, or a Rust proxy and a Python one, may share it, but two
    /// proxies for different MCP servers must not.  The upstream tokens are
    /// kept in it, so wrap it with `fastmcp_store_encrypted::EncryptedStore`
    /// and [`ServerKeys::storage_key`], as Python wraps its default store.
    /// Required.
    pub fn store(mut self, store: impl Store) -> Self {
        self.store = Some(AnyStore::new(store));
        self
    }

    /// Signs the proxy's tokens with a key derived from `passphrase`, as
    /// Python's `jwt_signing_key` string.  Without a key, it is derived
    /// from the upstream client secret.
    pub fn jwt_signing_key(mut self, passphrase: impl Into<String>) -> Self {
        self.signing_key = Some(SigningKey::Passphrase(passphrase.into()));
        self
    }

    /// Signs the proxy's tokens with `key`, as Python's `jwt_signing_key`
    /// bytes.  They must be UTF-8.
    pub fn jwt_signing_key_bytes(mut self, key: impl Into<Vec<u8>>) -> Self {
        self.signing_key = Some(SigningKey::Bytes(key.into()));
        self
    }

    /// Whether users approve each client first; [`Consent::Required`] by
    /// default.
    pub fn consent(mut self, consent: Consent) -> Self {
        self.consent = consent;
        self
    }

    /// What the consent page shows about the MCP server.
    pub fn consent_page(mut self, page: ConsentPage) -> Self {
        self.consent_page = page;
        self
    }

    /// Accepts SEP-990 identity assertions at the token endpoint, with the
    /// JWT bearer grant, which every client may then use.
    pub fn identity_assertion(mut self, assertions: IdentityAssertion) -> Self {
        self.identity_assertion = Some(assertions);
        self
    }

    /// The upstream access token's lifetime when the provider does not say:
    /// by default an hour when it issued a refresh token, and a year when
    /// it did not.
    pub fn fallback_access_token_expiry(mut self, expiry: Duration) -> Self {
        self.fallback_access_token_expiry = Some(expiry);
        self
    }

    /// The upstream refresh token's lifetime when the provider does not
    /// say; a year by default.
    pub fn fallback_refresh_token_expiry(mut self, expiry: Duration) -> Self {
        self.fallback_refresh_token_expiry = Some(expiry);
        self
    }

    /// The lifetime of the access tokens the proxy issues, in place of the
    /// upstream access token's.  The upstream token is still checked, and
    /// refreshed, on every request.  Without an upstream refresh token it
    /// cannot exceed the upstream token's lifetime.
    pub fn access_token_expiry(mut self, expiry: Duration) -> Self {
        self.access_token_expiry = Some(expiry);
        self
    }

    /// Refreshes an upstream access token this long before it expires.
    pub fn token_expiry_threshold(mut self, threshold: Duration) -> Self {
        self.token_expiry_threshold = threshold;
        self
    }

    /// How long a registered client is kept without getting tokens; each
    /// token exchange and refresh starts it again.  Forever by default, as
    /// in Python, so without it open registration can grow the store
    /// without bound, by up to 64 KiB a client.
    pub fn client_registration_ttl(mut self, ttl: Duration) -> Self {
        self.client_registration_ttl = Some(ttl);
        self
    }

    /// Resolves client IDs that are client ID metadata document URLs with
    /// `manager`, in place of one with the proxy's scopes and redirect
    /// patterns.  The proxy's
    /// [`allowed_client_redirect_uris`](Self::allowed_client_redirect_uris)
    /// apply to document clients whatever the manager allows.
    pub fn cimd(mut self, manager: CimdClientManager) -> Self {
        self.cimd = Some(manager);
        self
    }

    /// Whether the proxy resolves client ID metadata documents; on by
    /// default.
    pub fn cimd_enabled(mut self, enabled: bool) -> Self {
        self.cimd_enabled = enabled;
        self
    }

    /// Makes the requests to the upstream provider with `client`, in place
    /// of one that follows no redirects.  Each request has a 30-second
    /// timeout.
    pub fn http_client(mut self, client: reqwest::Client) -> Self {
        self.http_client = Some(client);
        self
    }

    /// Customizes the proxy for its upstream provider.
    pub fn hooks(mut self, hooks: impl ProxyHooks) -> Self {
        self.hooks = Arc::new(hooks);
        self
    }

    /// Reads the time from `clock` instead of the system clock.
    pub fn clock(mut self, clock: impl Clock) -> Self {
        self.clock = Arc::new(clock);
        self
    }

    /// Verifies the upstream ID token in place of the access token.
    pub(crate) fn id_token_verification(mut self) -> Self {
        self.verify_id_token = true;
        self
    }

    /// Keeps the provider's discovery document for
    /// [`OAuthProxy::oidc_configuration`].
    pub(crate) fn oidc_configuration(mut self, configuration: OidcConfiguration) -> Self {
        self.oidc = Some(configuration);
        self
    }

    /// The proxy.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] when an option is missing or not valid: no store, no
    /// key to sign tokens with, an identity assertion configuration it
    /// cannot use, or, without a consent page, no client redirect patterns
    /// and no
    /// [`insecure_allow_any_client_redirect_uri`](Self::insecure_allow_any_client_redirect_uri).
    pub fn build(self) -> Result<OAuthProxy, ConfigError> {
        let store = self.check()?;
        let source = match &self.signing_key {
            Some(SigningKey::Passphrase(passphrase)) => KeySource::Passphrase(passphrase),
            Some(SigningKey::Bytes(bytes)) => KeySource::Bytes(bytes),
            None => KeySource::UpstreamClientSecret(self.client_secret.as_deref().unwrap_or("")),
        };
        let keys = ServerKeys::derive(source).map_err(|_| {
            ConfigError::new(
                "a proxy without an upstream client secret needs a jwt_signing_key, which must be UTF-8",
            )
        })?;
        self.warn();
        let http = match &self.http_client {
            Some(client) => client.clone(),
            None => crate::upstream::no_redirects()?,
        };
        let required_scopes = self
            .required_scopes
            .clone()
            .unwrap_or_else(|| self.verifier.required_scopes());
        let default_scopes = match &self.valid_scopes {
            Some(valid) if !valid.is_empty() => valid.clone(),
            _ => required_scopes.clone(),
        };
        let redirect_path = format!(
            "/{}",
            self.redirect_path
                .as_deref()
                .unwrap_or(DEFAULT_REDIRECT_PATH)
                .trim_start_matches('/')
        );
        let callback_url = format!("{}{redirect_path}", self.base_url.trim_end_matches('/'));
        let method = self.auth_method.unwrap_or(if self.client_secret.is_some() {
            UpstreamAuthMethod::ClientSecretBasic
        } else {
            UpstreamAuthMethod::None
        });
        let core = Arc::new(Core {
            consent: self.consent_settings(&keys),
            assertions: self.identity_assertion.clone().map(AssertionValidator::new),
            upstream: UpstreamClient {
                client_id: self.client_id.clone(),
                client_secret: self.client_secret.clone(),
                method,
                http,
                clock: self.clock.clone(),
            },
            records: Collections::new(&store),
            verifier: self.verifier.clone(),
            signing_key: keys.signing_key().to_owned(),
            default_scopes: default_scopes.clone(),
            required_scopes: required_scopes.clone(),
            callback_url,
            redirect_path,
            server_issuer: OnceLock::new(),
            issuer: Mutex::new(None),
            locks: RefreshLocks::default(),
            hooks: self.hooks.clone(),
            clock: self.clock.clone(),
            settings: Settings {
                authorization_endpoint: self.authorization_endpoint.clone(),
                token_endpoint: self.token_endpoint.clone(),
                revocation_endpoint: self.revocation_endpoint.clone(),
                allowed_client_redirect_uris: self.allowed_client_redirect_uris.clone(),
                insecure_allow_any_client_redirect_uri: self.insecure_allow_any_client_redirect_uri,
                valid_scopes: self.valid_scopes.clone().filter(|v| !v.is_empty()),
                forward_pkce: self.forward_pkce,
                forward_resource: self.forward_resource,
                extra_authorize_params: self.extra_authorize_params.clone(),
                extra_token_params: self.extra_token_params.clone(),
                fallback_access_token_expiry: self.fallback_access_token_expiry.map(secs),
                fallback_refresh_token_expiry: self
                    .fallback_refresh_token_expiry
                    .unwrap_or(REFRESH_TOKEN_EXPIRY),
                access_token_expiry: self.access_token_expiry.map(secs),
                token_expiry_threshold: self.token_expiry_threshold,
                client_registration_ttl: self.client_registration_ttl,
                verify_id_token: self.verify_id_token,
            },
        });
        let server = self.server(&core, &default_scopes, &required_scopes, false)?;
        let revocation = self.server(&core, &default_scopes, &required_scopes, true)?;
        let _ = core.server_issuer.set(server.issuer().to_owned());
        Ok(OAuthProxy {
            core,
            server,
            revocation,
            oidc: self.oidc.map(Arc::new),
        })
    }

    /// What the consent page works with.  The cookies are signed with the
    /// upstream client secret, or the signing key without one, as Python
    /// signs them.
    fn consent_settings(&self, keys: &ServerKeys) -> ConsentSettings {
        let base_url = self.base_url.trim_end_matches('/');
        let secret = self.client_secret.clone();
        ConsentSettings {
            mode: self.consent,
            page: self.consent_page.clone(),
            url: format!("{base_url}{}", consent::CONSENT_PATH),
            https: is_https(base_url),
            cookie_key: secret
                .unwrap_or_else(|| keys.signing_key().to_owned())
                .into_bytes(),
        }
    }

    /// Refuses options the proxy cannot work with.
    fn check(&self) -> Result<AnyStore, ConfigError> {
        let refuse = |message: &str| Err(ConfigError::new(message));
        let Some(store) = self.store.clone() else {
            return refuse(
                "a proxy needs a store; for Python FastMCP's default, wrap a fastmcp_store_file::FileStore with fastmcp_store_encrypted::EncryptedStore and ServerKeys::storage_key",
            );
        };
        if let Some(assertions) = &self.identity_assertion {
            assertions.check()?;
        }
        // Without a consent page, redirect patterns are all that stop a
        // client from sending a user's code anywhere.
        if !self.consent.shows_page()
            && self.allowed_client_redirect_uris.is_none()
            && !self.insecure_allow_any_client_redirect_uri
        {
            return refuse(
                "a proxy without a consent page needs allowed_client_redirect_uris, such as [\"http://localhost:*\"], since otherwise anyone can register a client that redirects to them and receive a code for any user who follows a link; set insecure_allow_any_client_redirect_uri only for local development and tests",
            );
        }
        if self.client_id.is_empty() {
            return refuse("the upstream client ID is required");
        }
        Ok(store)
    }

    /// Logs Python `FastMCP`'s warnings about options that weaken the
    /// proxy.
    fn warn(&self) {
        let patterns = self.allowed_client_redirect_uris.as_ref();
        if patterns.is_some_and(Vec::is_empty) {
            tracing::warn!("{NO_REDIRECT_URIS}");
        }
        if self.insecure_allow_any_client_redirect_uri
            && patterns.is_none()
            && !self.consent.shows_page()
        {
            tracing::warn!("{ANY_REDIRECT_URI}");
        }
        match self.consent {
            Consent::Disabled => tracing::warn!("{NO_CONSENT}"),
            Consent::External => tracing::info!("{EXTERNAL_CONSENT}"),
            Consent::Remember => tracing::info!("{REMEMBER_CONSENT}"),
            Consent::Required => {}
        }
        if self.consent.shows_page() && !is_https(&self.base_url) {
            tracing::warn!("{INSECURE_COOKIES}");
        }
    }

    /// The authorization server the proxy serves: open registration of
    /// public clients with the proxy's scopes, revocation when the
    /// upstream provider revokes, and client ID metadata documents.  The
    /// revocation server loads tokens as Python's `RevocationProvider`
    /// does.
    fn server(
        &self,
        core: &Arc<Core>,
        default_scopes: &[String],
        required_scopes: &[String],
        revocation: bool,
    ) -> Result<AuthorizationServer<ProxyBackend>, ConfigError> {
        let mut registration = ClientRegistrationOptions::new();
        if !default_scopes.is_empty() {
            registration = registration
                .valid_scopes(default_scopes.to_vec())
                .default_scopes(default_scopes.to_vec());
        }
        let backend = ProxyBackend {
            core: core.clone(),
            revocation,
        };
        let mut builder = AuthorizationServer::builder(backend, self.base_url.clone())
            .client_registration(registration)
            .revocation(self.revocation_endpoint.is_some())
            .required_scopes(required_scopes.to_vec())
            .unknown_client_help(true)
            .token_endpoint_auth_methods(["none"])
            .public_registration()
            .document_patterns(self.allowed_client_redirect_uris.clone())
            .unchecked_redirects(self.allowed_client_redirect_uris.is_none());
        if let Some(assertions) = &self.identity_assertion {
            builder = builder
                .identity_assertion(true)
                .identity_assertion_public_clients(assertions.allows_public_clients());
        }
        if let Some(url) = &self.resource_base_url {
            builder = builder.resource_base_url(url.clone());
        }
        if let Some(url) = &self.issuer_url {
            builder = builder.issuer_url(url.clone());
        }
        if let Some(url) = &self.service_documentation_url {
            builder = builder.service_documentation_url(url.clone());
        }
        if self.cimd_enabled {
            builder = builder.cimd(
                self.cimd
                    .clone()
                    .unwrap_or_else(|| self.default_cimd(default_scopes)),
            );
        }
        builder.build()
    }

    /// The manager a proxy resolves documents with when it is given none.
    fn default_cimd(&self, default_scopes: &[String]) -> CimdClientManager {
        let mut manager = CimdClientManager::builder()
            .default_scope(default_scopes.join(" "))
            .valid_scopes(default_scopes.to_vec());
        if let Some(patterns) = &self.allowed_client_redirect_uris {
            manager = manager.allowed_redirect_uri_patterns(patterns.clone());
        }
        manager.build()
    }
}

/// Python `FastMCP`'s warnings about options that weaken a proxy.
const NO_REDIRECT_URIS: &str = "allowed_client_redirect_uris is empty list; no redirect URIs will be accepted. This will block all OAuth clients.";
const ANY_REDIRECT_URI: &str = "insecure_allow_any_client_redirect_uri is set: any client may register any redirect URI, and without a consent page anyone can receive a code for a user who follows their link. Only use it for local development or testing.";
const NO_CONSENT: &str = "Authorization consent screen disabled - only use for local development or testing. In production, this screen protects against confused deputy attacks.";
const EXTERNAL_CONSENT: &str = "Built-in consent screen disabled; consent is handled externally.";
const REMEMBER_CONSENT: &str = "Consent screen in 'remember' mode: silent consent on return visits for previously-approved clients (with Sec-Fetch-Site gating). Set consent to Consent::Required for strongest protection against AS-in-the-middle attacks.";
const INSECURE_COOKIES: &str =
    "Using non-secure cookies for development; deploy with HTTPS for production.";

/// Sets `name` in `params` as Python's `dict.update` does: a name already
/// there keeps its place.
fn set_param(params: &mut Vec<(String, String)>, name: String, value: String) {
    match params.iter_mut().find(|(n, _)| *n == name) {
        Some(param) => param.1 = value,
        None => params.push((name, value)),
    }
}

/// Whether `url` is served over HTTPS.
fn is_https(url: &str) -> bool {
    url.to_ascii_lowercase().starts_with("https://")
}

/// `duration` in whole seconds, as an `i64`.
fn secs(duration: Duration) -> i64 {
    i64::try_from(duration.as_secs()).unwrap_or(i64::MAX)
}

/// The options a proxy works with, resolved.
#[derive(Debug)]
#[expect(
    clippy::struct_excessive_bools,
    reason = "each is one of Python's options"
)]
pub(crate) struct Settings {
    authorization_endpoint: String,
    token_endpoint: String,
    revocation_endpoint: Option<String>,
    allowed_client_redirect_uris: Option<Vec<String>>,
    insecure_allow_any_client_redirect_uri: bool,
    /// The scopes clients may request, when the application set them.
    valid_scopes: Option<Vec<String>>,
    forward_pkce: bool,
    forward_resource: bool,
    extra_authorize_params: Vec<(String, String)>,
    extra_token_params: Vec<(String, String)>,
    fallback_access_token_expiry: Option<i64>,
    fallback_refresh_token_expiry: Duration,
    access_token_expiry: Option<i64>,
    token_expiry_threshold: Duration,
    client_registration_ttl: Option<Duration>,
    /// Whether the upstream ID token is verified in place of the access
    /// token, as an `OIDCProxy` with `verify_id_token` does.
    verify_id_token: bool,
}

/// What every part of a proxy shares.
pub(crate) struct Core {
    settings: Settings,
    consent: ConsentSettings,
    /// Checks identity assertions, when the proxy accepts them.
    assertions: Option<AssertionValidator>,
    verifier: DynAuthProvider,
    upstream: UpstreamClient,
    /// The base64url text of the signing key.
    signing_key: String,
    default_scopes: Vec<String>,
    required_scopes: Vec<String>,
    callback_url: String,
    redirect_path: String,
    /// The authorization server's issuer.
    server_issuer: OnceLock<String>,
    /// The issuer of the proxy's tokens, bound to the MCP endpoint's
    /// resource URL when the routes are built.
    issuer: Mutex<Option<JwtIssuer>>,
    locks: RefreshLocks,
    records: Collections,
    hooks: Arc<dyn DynHooks>,
    clock: Arc<dyn Clock>,
}

impl std::fmt::Debug for Core {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Core")
            .field("settings", &self.settings)
            .field("upstream", &self.upstream)
            .finish_non_exhaustive()
    }
}

impl Core {
    /// The issuer of the proxy's tokens, or `None` before the routes are
    /// built, when the proxy does not yet know which resource they are for.
    fn jwt(&self) -> Option<JwtIssuer> {
        self.issuer
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    /// The authorization server's issuer.
    fn server_issuer(&self) -> &str {
        self.server_issuer.get().map_or("", String::as_str)
    }

    fn now(&self) -> SystemTime {
        self.clock.now()
    }

    /// The time now as Python's `time.time()` gives it.
    fn py_now(&self) -> f64 {
        py_time(self.now())
    }
}

/// `time` as Python's `time.time()` gives it, to the microsecond.
#[expect(
    clippy::cast_precision_loss,
    reason = "microseconds since the epoch are far below 2^52"
)]
pub(crate) fn py_time(time: SystemTime) -> f64 {
    let since = time.duration_since(UNIX_EPOCH).unwrap_or_default();
    since.as_micros() as f64 / 1e6
}

/// `time` in whole seconds since the Unix epoch.
pub(crate) fn unix_seconds(time: SystemTime) -> i64 {
    let since = time.duration_since(UNIX_EPOCH).unwrap_or_default();
    i64::try_from(since.as_secs()).unwrap_or(i64::MAX)
}

/// `N` random bytes as URL-safe base64 without padding, as Python's
/// `secrets.token_urlsafe(N)`.
fn token_urlsafe<const N: usize>() -> String {
    let bytes: [u8; N] = rand::rng().random();
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(bytes)
}

/// A store failure, for the provider's error.
fn failed(error: impl std::error::Error + Send + Sync + 'static) -> crate::ProviderError {
    crate::ProviderError::failed(error)
}

/// An authorization server for MCP clients in front of an upstream
/// identity provider that does not support dynamic client registration,
/// such as GitHub or Google.  It is Python `FastMCP`'s `OAuthProxy`, and a
/// Rust proxy and a Python proxy with the same options can share a store.
///
/// Clients register with the proxy, which holds one OAuth app at the
/// upstream provider.  An authorization goes to the provider with the
/// proxy's own callback and PKCE; the callback exchanges the provider's
/// code for its tokens, and gives the client a code of the proxy's.  For
/// that code the client gets the proxy's own HS256 JWTs, which name the
/// upstream tokens by a `jti`.  On every MCP request the proxy looks up the
/// upstream access token, verifies it with the upstream verifier, and
/// refreshes it when it has expired.  Upstream tokens never reach a client.
///
/// Give it to [`FastMCP::auth`](fastmcp::FastMCP::auth); its routes include
/// the callback.
#[derive(Debug, Clone)]
pub struct OAuthProxy {
    core: Arc<Core>,
    server: AuthorizationServer<ProxyBackend>,
    revocation: AuthorizationServer<ProxyBackend>,
    oidc: Option<Arc<OidcConfiguration>>,
}

impl OAuthProxy {
    /// A builder for a proxy in front of the upstream provider whose
    /// authorization and token endpoints are `authorization_endpoint` and
    /// `token_endpoint`, where the proxy's OAuth app is `client_id`, with
    /// `verifier` checking the provider's tokens, and with its own routes
    /// under `base_url`, such as `https://mcp.example.com`.
    pub fn builder(
        authorization_endpoint: impl Into<String>,
        token_endpoint: impl Into<String>,
        client_id: impl Into<String>,
        verifier: impl AuthProvider,
        base_url: impl Into<String>,
    ) -> OAuthProxyBuilder {
        OAuthProxyBuilder {
            authorization_endpoint: authorization_endpoint.into(),
            token_endpoint: token_endpoint.into(),
            client_id: client_id.into(),
            verifier: DynAuthProvider::new(verifier),
            base_url: base_url.into(),
            client_secret: None,
            revocation_endpoint: None,
            auth_method: None,
            required_scopes: None,
            resource_base_url: None,
            redirect_path: None,
            issuer_url: None,
            service_documentation_url: None,
            allowed_client_redirect_uris: None,
            insecure_allow_any_client_redirect_uri: false,
            valid_scopes: None,
            forward_pkce: true,
            forward_resource: true,
            extra_authorize_params: Vec::new(),
            extra_token_params: Vec::new(),
            store: None,
            signing_key: None,
            consent: Consent::default(),
            consent_page: ConsentPage::new(),
            identity_assertion: None,
            fallback_access_token_expiry: None,
            fallback_refresh_token_expiry: None,
            access_token_expiry: None,
            token_expiry_threshold: Duration::ZERO,
            client_registration_ttl: None,
            cimd: None,
            cimd_enabled: true,
            http_client: None,
            hooks: Arc::new(()),
            clock: Arc::new(SystemClock),
            verify_id_token: false,
            oidc: None,
        }
    }

    /// The issuer the metadata advertises.
    pub fn issuer(&self) -> &str {
        self.server.issuer()
    }

    /// The URL of the callback the upstream provider's OAuth app must
    /// register.
    pub fn callback_url(&self) -> &str {
        &self.core.callback_url
    }

    /// The provider's discovery document, for a proxy that
    /// [`OidcProxyBuilder`](crate::OidcProxyBuilder) configured.
    pub fn oidc_configuration(&self) -> Option<&OidcConfiguration> {
        self.oidc.as_deref()
    }
}

impl AuthProvider for OAuthProxy {
    /// Verifies a token the proxy issued and returns what the upstream
    /// verifier says about the upstream access token it names, which is
    /// refreshed first when it has expired.  The token is the upstream
    /// token's, with the claims the proxy's token carries under
    /// `upstream_claims`.
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        match self.core.load_access_token(token).await {
            Ok(Some(token)) => Ok(token),
            Ok(None) => Err(VerifyError::invalid("the proxy does not accept the token")),
            Err(error) => Err(VerifyError::unavailable(error)),
        }
    }

    fn required_scopes(&self) -> Vec<String> {
        self.server.required_scopes()
    }

    fn scopes_supported(&self) -> Vec<String> {
        self.server.scopes_supported()
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        self.server.resource_url(mcp_path)
    }

    /// The authorization server's routes, with the proxy's `/revoke`, its
    /// callback, and the consent page at `/consent` when it shows one.  It also binds the tokens the proxy issues to the MCP
    /// endpoint's resource URL: a token's `aud` is that URL, and a token
    /// whose `aud` is not is refused.
    fn routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        let mut routes = self.server.routes(mcp_path);
        let resource = self.server.resource().map(str::to_owned);
        let issuer = resource.as_ref().and_then(|resource| {
            let issuer = self.server.issuer().to_owned();
            let clock = self.core.clock.clone();
            JwtIssuer::new(issuer, resource.clone(), &self.core.signing_key, clock)
        });
        *self
            .core
            .issuer
            .lock()
            .unwrap_or_else(PoisonError::into_inner) = issuer;
        let mut revocation: HashMap<String, AuthRoute> = self
            .revocation
            .routes(mcp_path)
            .into_iter()
            .filter(|r| r.path() == "/revoke")
            .map(|r| (r.path().to_owned(), r))
            .collect();
        for route in &mut routes {
            if let Some(revoke) = revocation.remove(route.path()) {
                *route = revoke;
            }
        }
        routes.push(callback::route(self.core.clone(), self.server.clone()));
        if self.core.consent.mode.shows_page() {
            routes.push(consent::route(self.core.clone(), self.server.clone()));
        }
        self.core.hooks.set_mcp_path(mcp_path, resource.as_deref());
        self.core.hooks.routes(mcp_path, routes)
    }

    fn well_known_routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        self.server.well_known_routes(mcp_path)
    }
}
