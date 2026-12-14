//! [`AuthorizationServer`]: the endpoints of an OAuth authorization server
//! over an [`OAuthProvider`], served by a `FastMCP` server as its
//! [`AuthProvider`].  It is Python `FastMCP`'s `OAuthProvider` base class.

use std::{
    sync::{Arc, OnceLock},
    time::Duration,
};

use fastmcp::{
    AccessToken,
    auth::{AuthProvider, AuthRoute, VerifyError},
};
use fastmcp_auth::ProtectedResourceMetadata;
use serde::Serialize;

use crate::{
    ClientInfo, ProviderError,
    cimd::CimdClientManager,
    handlers,
    provider::{JWT_BEARER_GRANT_TYPE, OAuthProvider},
};

const AUTHORIZATION_SERVER_METADATA: &str = "/.well-known/oauth-authorization-server";
const OPENID_CONFIGURATION: &str = "/.well-known/openid-configuration";
const ID_JAG_GRANT_PROFILE: &str = "urn:ietf:params:oauth:grant-profile:id-jag";

/// A configuration the server cannot run with: a URL that is not an http
/// or https URL, or an issuer that RFC 8414 does not allow.  It is the
/// `ValueError` of Python's constructor.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("{0}")]
pub struct ConfigError(String);

impl ConfigError {
    pub(crate) fn new(message: impl Into<String>) -> Self {
        Self(message.into())
    }
}

/// How clients register themselves at `/register` (RFC 7591).  It is the
/// MCP SDK's `ClientRegistrationOptions`, enabled.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub struct ClientRegistrationOptions {
    /// The scopes a client may register for; any scope when `None`.
    pub valid_scopes: Option<Vec<String>>,
    /// The scopes a client gets when it registers without a `scope`.
    pub default_scopes: Option<Vec<String>>,
    /// How long an issued secret lasts; forever when `None`.
    pub client_secret_expiry: Option<Duration>,
}

impl ClientRegistrationOptions {
    /// Registration that accepts any scope and issues secrets that never
    /// expire.
    pub fn new() -> Self {
        Self::default()
    }

    /// Accepts only `scopes` in a registration, and advertises them as
    /// `scopes_supported`.
    #[must_use]
    pub fn valid_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.valid_scopes = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// Gives `scopes` to a client that registers without a `scope`.
    #[must_use]
    pub fn default_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.default_scopes = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// Issues secrets that expire `expiry` after registration.
    #[must_use]
    pub fn client_secret_expiry(mut self, expiry: Duration) -> Self {
        self.client_secret_expiry = Some(expiry);
        self
    }
}

/// Builds an [`AuthorizationServer`]; [`AuthorizationServer::builder`]
/// makes one.
#[derive(Debug)]
#[must_use]
#[expect(
    clippy::struct_excessive_bools,
    reason = "each bool is a builder option that enables one feature"
)]
pub struct AuthorizationServerBuilder<P> {
    provider: P,
    base_url: String,
    resource_base_url: Option<String>,
    issuer_url: Option<String>,
    service_documentation_url: Option<String>,
    registration: Option<ClientRegistrationOptions>,
    revocation: bool,
    required_scopes: Vec<String>,
    identity_assertion: bool,
    identity_assertion_public_clients: bool,
    issuer_in_redirects: bool,
    unknown_client_help: bool,
    token_endpoint_auth_methods: Option<Vec<String>>,
    cimd: Option<CimdClientManager>,
    document_patterns: Option<Vec<String>>,
    public_registration: bool,
    unchecked_redirects: bool,
}

impl<P: OAuthProvider> AuthorizationServerBuilder<P> {
    /// Answers an error at `/authorize` with an error for the person,
    /// never a redirect, for a server whose clients' redirect URIs nobody
    /// vouched for, such as an OAuth proxy without redirect patterns.  A
    /// redirect would reach the URI before the person sees it on the
    /// consent page, which makes the server an open redirector (RFC 9700
    /// section 4.11.2).
    pub(crate) fn unchecked_redirects(mut self, unchecked: bool) -> Self {
        self.unchecked_redirects = unchecked;
        self
    }

    /// Requires every redirect URI of a client resolved from a client ID
    /// metadata document to match `patterns` too, whatever its manager
    /// allows.
    pub(crate) fn document_patterns(mut self, patterns: Option<Vec<String>>) -> Self {
        self.document_patterns = patterns;
        self
    }

    /// Registers every client as a public client, with no secret, for a
    /// server that never authenticates its clients.
    pub(crate) fn public_registration(mut self) -> Self {
        self.public_registration = true;
        self
    }

    /// Serves the protected resource metadata, and builds the resource URL,
    /// from `url` instead of the base URL.
    pub fn resource_base_url(mut self, url: impl Into<String>) -> Self {
        self.resource_base_url = Some(url.into());
        self
    }

    /// The issuer the metadata advertises; the base URL when not set.  The
    /// endpoints stay at the base URL.  An issuer with a path is
    /// discovered at a path-aware metadata URL, which
    /// [`well_known_routes`](AuthProvider::well_known_routes) serves.
    pub fn issuer_url(mut self, url: impl Into<String>) -> Self {
        self.issuer_url = Some(url.into());
        self
    }

    /// The `service_documentation` the metadata advertises.
    pub fn service_documentation_url(mut self, url: impl Into<String>) -> Self {
        self.service_documentation_url = Some(url.into());
        self
    }

    /// Serves `/register`, where clients register themselves (RFC 7591).
    pub fn client_registration(mut self, options: ClientRegistrationOptions) -> Self {
        self.registration = Some(options);
        self
    }

    /// Serves `/revoke`, where clients revoke tokens (RFC 7009).
    pub fn revocation(mut self, enabled: bool) -> Self {
        self.revocation = enabled;
        self
    }

    /// Requires `scopes` on every MCP request.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = scopes.into_iter().map(Into::into).collect();
        self
    }

    /// Accepts the SEP-990 identity assertion grant at the token endpoint,
    /// which [`OAuthProvider::exchange_identity_assertion`] handles, and
    /// advertises it in the metadata.  Only confidential clients may use
    /// it unless [`identity_assertion_public_clients`] says otherwise.
    ///
    /// [`identity_assertion_public_clients`]: Self::identity_assertion_public_clients
    pub fn identity_assertion(mut self, enabled: bool) -> Self {
        self.identity_assertion = enabled;
        self
    }

    /// Lets public clients, which do not authenticate, use the identity
    /// assertion grant, as Python `FastMCP` does.  Off by default: without
    /// client authentication the assertion is the only credential, so
    /// whoever holds a stolen one can redeem it.
    pub fn identity_assertion_public_clients(mut self, enabled: bool) -> Self {
        self.identity_assertion_public_clients = enabled;
        self
    }

    /// Adds the RFC 9207 `iss` parameter to every redirect back to a client
    /// that carries a `code` or an `error`, and advertises that in the
    /// metadata, as Python `FastMCP`'s enhanced authorization handler does.
    /// On by default, so a client that talks to several authorization
    /// servers can tell which one answered; Python's base server leaves it
    /// off.
    pub fn issuer_in_redirects(mut self, enabled: bool) -> Self {
        self.issuer_in_redirects = enabled;
        self
    }

    /// Answers an authorization request from a client the server does not
    /// know with a page that tells the person to reconnect, or JSON that
    /// points the client at `/register`, as Python `FastMCP`'s enhanced
    /// authorization handler does.
    pub fn unknown_client_help(mut self, enabled: bool) -> Self {
        self.unknown_client_help = enabled;
        self
    }

    /// The `token_endpoint_auth_methods_supported` the metadata advertises,
    /// instead of `client_secret_post` and `client_secret_basic`.
    pub fn token_endpoint_auth_methods<S: Into<String>>(
        mut self,
        methods: impl IntoIterator<Item = S>,
    ) -> Self {
        self.token_endpoint_auth_methods = Some(methods.into_iter().map(Into::into).collect());
        self
    }

    /// Resolves each client ID that is an https URL as a client ID metadata
    /// document with `manager`, accepts `private_key_jwt` client
    /// authentication for those clients, and advertises both.  A manager
    /// without valid scopes gets those of
    /// [`client_registration`](Self::client_registration), so a document
    /// cannot claim a scope that registration would refuse; without those,
    /// the [`required_scopes`](Self::required_scopes); and without either,
    /// none, so a document client gets no scope.  Python does the same.  A
    /// disabled manager is the same as none.
    pub fn cimd(mut self, manager: CimdClientManager) -> Self {
        self.cimd = Some(manager);
        self
    }

    /// The server.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] when a URL is not an http or https URL, or the
    /// issuer is not https (except on localhost) or has a query or
    /// fragment, as RFC 8414 section 2 requires.
    pub fn build(self) -> Result<AuthorizationServer<P>, ConfigError> {
        let base = web_url("base_url", &self.base_url)?;
        let issuer = match &self.issuer_url {
            Some(url) => web_url("issuer_url", url)?,
            None => base.clone(),
        };
        // The SDK checks the base URL, where its routes are, and the issuer
        // is what clients compare, so both must pass.
        check_issuer(&base)?;
        check_issuer(&issuer)?;
        if let Some(url) = &self.resource_base_url {
            web_url("resource_base_url", url)?;
        }
        let service_documentation = self
            .service_documentation_url
            .as_deref()
            .map(|url| web_url("service_documentation_url", url).map(String::from))
            .transpose()?;
        let endpoint_base = base.as_str().trim_end_matches('/').to_owned();
        let valid_scopes = self
            .registration
            .as_ref()
            .and_then(|r| r.valid_scopes.clone())
            .unwrap_or_else(|| self.required_scopes.clone());
        let mut config = Config {
            endpoint_base,
            issuer: issuer.to_string(),
            metadata: String::new(),
            base_url: base.to_string(),
            resource_base_url: self.resource_base_url,
            registration: self.registration,
            revocation: self.revocation,
            required_scopes: self.required_scopes,
            identity_assertion: self.identity_assertion,
            identity_assertion_public_clients: self.identity_assertion_public_clients,
            issuer_in_redirects: self.issuer_in_redirects,
            unknown_client_help: self.unknown_client_help,
            cimd: cimd(self.cimd, valid_scopes),
            document_patterns: self.document_patterns,
            public_registration: self.public_registration,
            unchecked_redirects: self.unchecked_redirects,
            resource: OnceLock::new(),
        };
        config.metadata =
            config.metadata_json(service_documentation, self.token_endpoint_auth_methods);
        Ok(AuthorizationServer {
            shared: Arc::new(Shared {
                provider: self.provider,
                config,
            }),
        })
    }
}

/// The manager the server resolves documents with: none when it is
/// disabled, and limited to `valid` when it has no valid scopes of its own.
fn cimd(manager: Option<CimdClientManager>, valid: Vec<String>) -> Option<CimdClientManager> {
    let manager = manager.filter(CimdClientManager::is_enabled)?;
    Some(manager.with_valid_scopes_if_unset(valid))
}

/// `raw` parsed as pydantic's `AnyHttpUrl` parses it.
fn web_url(option: &str, raw: &str) -> Result<url::Url, ConfigError> {
    let url = url::Url::parse(raw.trim()).ok();
    url.filter(|url| matches!(url.scheme(), "http" | "https") && url.has_host())
        .ok_or_else(|| ConfigError::new(format!("{option} {raw:?} is not an http or https URL")))
}

/// The MCP SDK's `validate_issuer_url`.
fn check_issuer(issuer: &url::Url) -> Result<(), ConfigError> {
    let local = matches!(issuer.host_str(), Some("localhost" | "127.0.0.1" | "[::1]"));
    if issuer.scheme() != "https" && !local {
        return Err(ConfigError::new("Issuer URL must be HTTPS"));
    }
    if issuer.fragment().is_some_and(|f| !f.is_empty()) {
        return Err(ConfigError::new("Issuer URL must not have a fragment"));
    }
    if issuer.query().is_some_and(|q| !q.is_empty()) {
        return Err(ConfigError::new("Issuer URL must not have a query string"));
    }
    Ok(())
}

/// The configuration every endpoint reads.
#[derive(Debug)]
#[expect(
    clippy::struct_excessive_bools,
    reason = "each bool is a builder option that enables one feature"
)]
pub(crate) struct Config {
    /// The base URL without its trailing `/`, which endpoint URLs extend.
    pub(crate) endpoint_base: String,
    /// The issuer, as the metadata writes it and `iss` repeats it.
    pub(crate) issuer: String,
    /// The authorization server metadata document.
    pub(crate) metadata: String,
    base_url: String,
    resource_base_url: Option<String>,
    pub(crate) registration: Option<ClientRegistrationOptions>,
    pub(crate) revocation: bool,
    required_scopes: Vec<String>,
    pub(crate) identity_assertion: bool,
    pub(crate) identity_assertion_public_clients: bool,
    pub(crate) issuer_in_redirects: bool,
    pub(crate) unknown_client_help: bool,
    pub(crate) cimd: Option<CimdClientManager>,
    /// Patterns every document client's redirect URIs must also match.
    document_patterns: Option<Vec<String>>,
    /// Whether registration issues no secrets, whatever the client asks.
    pub(crate) public_registration: bool,
    /// Whether an error at `/authorize` never redirects.
    pub(crate) unchecked_redirects: bool,
    /// The resource URL of the MCP endpoint, which the server learns when
    /// it serves its routes, and which every token it accepts must name.
    resource: OnceLock<String>,
}

impl Config {
    /// Whether `resource` is this server's MCP endpoint, ignoring a
    /// trailing `/`.  `None`, or a server that has not served its routes
    /// and so does not know its endpoint, is not.
    pub(crate) fn is_ours(&self, resource: Option<&str>) -> bool {
        let ours = self.resource.get().map(|r| r.trim_end_matches('/'));
        ours.is_some() && resource.map(|r| r.trim_end_matches('/')) == ours
    }

    /// The resource a code or token is issued for: this server's MCP
    /// endpoint, when the request names it or names none, and `None` for
    /// a request that names another resource, which RFC 8707 refuses with
    /// `invalid_target`.
    pub(crate) fn resource_for(&self, requested: Option<&str>) -> Option<String> {
        let ours = self.resource.get()?;
        (requested.is_none() || self.is_ours(requested)).then(|| ours.clone())
    }
}

/// RFC 8414 metadata, with the members and in the order of the MCP SDK's
/// `OAuthMetadata`, leaving out the members that are not set.
#[derive(Serialize)]
struct Metadata {
    issuer: String,
    authorization_endpoint: String,
    token_endpoint: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    registration_endpoint: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    scopes_supported: Option<Vec<String>>,
    response_types_supported: [&'static str; 1],
    grant_types_supported: Vec<&'static str>,
    token_endpoint_auth_methods_supported: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    service_documentation: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    revocation_endpoint: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    revocation_endpoint_auth_methods_supported: Option<[&'static str; 2]>,
    code_challenge_methods_supported: [&'static str; 1],
    #[serde(skip_serializing_if = "Option::is_none")]
    client_id_metadata_document_supported: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    authorization_response_iss_parameter_supported: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    authorization_grant_profiles_supported: Option<[&'static str; 1]>,
}

const SECRET_METHODS: [&str; 2] = ["client_secret_post", "client_secret_basic"];

impl Config {
    /// The URL of the endpoint at `path`.
    pub(crate) fn endpoint(&self, path: &str) -> String {
        format!("{}{path}", self.endpoint_base)
    }

    /// The MCP SDK's `build_metadata`, with Python `FastMCP`'s issuer and
    /// the additions of its OAuth proxy.
    fn metadata_json(
        &self,
        service_documentation: Option<String>,
        auth_methods: Option<Vec<String>>,
    ) -> String {
        let mut grant_types = vec!["authorization_code", "refresh_token"];
        if self.identity_assertion {
            grant_types.push(JWT_BEARER_GRANT_TYPE);
        }
        let mut auth_methods =
            auth_methods.unwrap_or_else(|| SECRET_METHODS.map(String::from).to_vec());
        if self.cimd.is_some() && !auth_methods.iter().any(|m| m == "private_key_jwt") {
            auth_methods.push("private_key_jwt".to_owned());
        }
        let registration = self.registration.as_ref();
        let metadata = Metadata {
            issuer: self.issuer.clone(),
            authorization_endpoint: self.endpoint("/authorize"),
            token_endpoint: self.endpoint("/token"),
            registration_endpoint: registration.map(|_| self.endpoint("/register")),
            scopes_supported: registration.and_then(|r| r.valid_scopes.clone()),
            response_types_supported: ["code"],
            grant_types_supported: grant_types,
            token_endpoint_auth_methods_supported: auth_methods,
            service_documentation,
            revocation_endpoint: self.revocation.then(|| self.endpoint("/revoke")),
            revocation_endpoint_auth_methods_supported: self.revocation.then_some(SECRET_METHODS),
            code_challenge_methods_supported: ["S256"],
            client_id_metadata_document_supported: self.cimd.as_ref().map(|_| true),
            authorization_response_iss_parameter_supported: self
                .issuer_in_redirects
                .then_some(true),
            authorization_grant_profiles_supported: self
                .identity_assertion
                .then_some([ID_JAG_GRANT_PROFILE]),
        };
        // Strings, lists of strings, and booleans always serialize.
        serde_json::to_string(&metadata).unwrap_or_default()
    }

    fn scopes_supported(&self) -> Vec<String> {
        let valid = self
            .registration
            .as_ref()
            .and_then(|r| r.valid_scopes.clone());
        valid.unwrap_or_else(|| self.required_scopes.clone())
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        let base = self.resource_base_url.as_deref().unwrap_or(&self.base_url);
        fastmcp_auth::resource_url(base, mcp_path)
    }

    /// The path the issuer adds to the metadata URLs (RFC 8414 section
    /// 3.1), without a trailing `/`, or `""` for an issuer at the root.
    fn issuer_path(&self) -> String {
        let path = url::Url::parse(&self.issuer).map(|u| u.path().to_owned());
        path.unwrap_or_default().trim_end_matches('/').to_owned()
    }
}

/// The provider and the configuration, which every endpoint shares.
#[derive(Debug)]
pub(crate) struct Shared<P> {
    pub(crate) provider: P,
    pub(crate) config: Config,
}

impl<P: OAuthProvider> Shared<P> {
    /// The client with `client_id`: from its metadata document when the ID
    /// is a document URL and the server resolves those, and otherwise from
    /// the provider.
    pub(crate) async fn client(
        &self,
        client_id: &str,
    ) -> Result<Option<ClientInfo>, ProviderError> {
        match &self.config.cimd {
            Some(cimd) if cimd.is_cimd_client_id(client_id) => {
                let client = cimd.get_client(client_id).await;
                Ok(client.map(|mut client| {
                    client
                        .required_patterns
                        .clone_from(&self.config.document_patterns);
                    client
                }))
            }
            _ => self.provider.get_client(client_id).await,
        }
    }
}

/// An OAuth 2.1 authorization server: it serves the endpoints of the MCP
/// authorization spec over an [`OAuthProvider`], and as a `FastMCP`
/// server's [`AuthProvider`], verifies the access tokens the provider
/// issued.  It is Python `FastMCP`'s `OAuthProvider`.
///
/// Its routes are the authorization server metadata at
/// `/.well-known/oauth-authorization-server`, `/authorize`, `/token`, the
/// protected resource metadata, and with the options that enable them,
/// `/register` and `/revoke`.  The metadata routes are public, so a browser
/// client on any origin can read them; the others get the server's Host and
/// Origin checks, as [`AuthRoute::new`] describes.
#[derive(Debug)]
pub struct AuthorizationServer<P> {
    shared: Arc<Shared<P>>,
}

impl<P> Clone for AuthorizationServer<P> {
    fn clone(&self) -> Self {
        Self {
            shared: self.shared.clone(),
        }
    }
}

impl<P: OAuthProvider> AuthorizationServer<P> {
    /// A builder for a server over `provider` whose endpoints are at
    /// `base_url`, such as `https://mcp.example.com`.
    pub fn builder(provider: P, base_url: impl Into<String>) -> AuthorizationServerBuilder<P> {
        AuthorizationServerBuilder {
            provider,
            base_url: base_url.into(),
            resource_base_url: None,
            issuer_url: None,
            service_documentation_url: None,
            registration: None,
            revocation: false,
            required_scopes: Vec::new(),
            identity_assertion: false,
            identity_assertion_public_clients: false,
            issuer_in_redirects: true,
            unknown_client_help: false,
            token_endpoint_auth_methods: None,
            cimd: None,
            document_patterns: None,
            public_registration: false,
            unchecked_redirects: false,
        }
    }

    /// The provider the server stores clients, codes, and tokens with.
    pub fn provider(&self) -> &P {
        &self.shared.provider
    }

    /// The issuer, as the metadata advertises it.
    pub fn issuer(&self) -> &str {
        &self.shared.config.issuer
    }

    /// The client with `client_id`, as the endpoints resolve it.
    pub(crate) async fn client(
        &self,
        client_id: &str,
    ) -> Result<Option<ClientInfo>, ProviderError> {
        self.shared.client(client_id).await
    }

    /// The resource URL of the MCP endpoint, once the server has served
    /// its routes.
    pub(crate) fn resource(&self) -> Option<&str> {
        self.shared.config.resource.get().map(String::as_str)
    }

    /// The redirect back to a client at `uri` with `params` and the issuer
    /// (RFC 9207), as Python `FastMCP`'s `OAuthProxy` sends it from its
    /// callback.
    pub(crate) fn issuer_redirect(&self, uri: &str, params: &[(&str, &str)]) -> String {
        // Only an `iss` in `params` makes this fail, and no caller passes it.
        crate::redirect::build_client_redirect(uri, params, &self.shared.config.issuer)
            .unwrap_or_default()
    }

    /// The authorization server metadata route at `path`.
    fn metadata_route(&self, path: String) -> AuthRoute {
        AuthRoute::public(
            path,
            handlers::metadata(self.shared.config.metadata.clone()),
        )
    }
}

impl<P: OAuthProvider> AuthProvider for AuthorizationServer<P> {
    /// The access token, when the provider knows it and it was issued for
    /// this server's MCP endpoint as its RFC 8707 resource.  The
    /// authorization endpoint names that resource on every code it issues,
    /// so a token without it came from somewhere else.  Python does not
    /// check the resource, so servers that share a store accept each
    /// other's tokens there.
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let token = self.shared.provider.load_access_token(token).await;
        let token = token.map_err(VerifyError::unavailable)?;
        let token =
            token.ok_or_else(|| VerifyError::invalid("the provider does not know the token"))?;
        if self.shared.config.is_ours(token.resource.as_deref()) {
            Ok(token)
        } else {
            Err(VerifyError::invalid(
                "the token was not issued for this server",
            ))
        }
    }

    fn required_scopes(&self) -> Vec<String> {
        self.shared.config.required_scopes.clone()
    }

    /// The valid scopes of client registration, or else the required
    /// scopes.
    fn scopes_supported(&self) -> Vec<String> {
        self.shared.config.scopes_supported()
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        self.shared.config.resource_url(mcp_path)
    }

    /// The routes of Python `FastMCP`'s `OAuthProvider.get_routes`.
    fn routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        let shared = &self.shared;
        let config = &shared.config;
        let mut routes = vec![
            self.metadata_route(AUTHORIZATION_SERVER_METADATA.to_owned()),
            AuthRoute::new("/authorize", handlers::authorize(shared.clone())),
            AuthRoute::new("/token", handlers::token(shared.clone())),
        ];
        if config.registration.is_some() {
            routes.push(AuthRoute::new(
                "/register",
                handlers::register(shared.clone()),
            ));
        }
        if config.revocation {
            routes.push(AuthRoute::new("/revoke", handlers::revoke(shared.clone())));
        }
        let resource = self.resource_url(mcp_path);
        let metadata = resource.map(|resource| {
            // The first path the server is served at is the one its tokens
            // name; a server serves one MCP endpoint.
            let _ = config.resource.set(resource.clone());
            let mut metadata = ProtectedResourceMetadata::new(resource, [config.issuer.clone()]);
            metadata.scopes_supported = Some(config.scopes_supported());
            metadata
        });
        routes.extend(metadata.and_then(|m| m.route().ok()));
        routes
    }

    /// The discovery routes of Python `FastMCP`'s
    /// `OAuthProvider.get_well_known_routes`, for an application that
    /// mounts the server below a path and serves these at its root: the
    /// metadata at its path-aware RFC 8414 URL when the issuer has a path,
    /// its `OpenID` Connect discovery alias, and the protected resource
    /// metadata.
    fn well_known_routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        let issuer_path = self.shared.config.issuer_path();
        let mut routes = Vec::new();
        for route in self.routes(mcp_path) {
            if route.path() != AUTHORIZATION_SERVER_METADATA {
                if route.path().starts_with("/.well-known/") {
                    routes.push(route);
                }
                continue;
            }
            if issuer_path.is_empty() {
                routes.push(route);
            } else {
                routes.push(
                    self.metadata_route(format!("{AUTHORIZATION_SERVER_METADATA}{issuer_path}")),
                );
                routes.push(self.metadata_route(format!("{OPENID_CONFIGURATION}{issuer_path}")));
            }
            routes.push(self.metadata_route(OPENID_CONFIGURATION.to_owned()));
        }
        routes
    }
}
