//! Use [`RemoteProvider`] when the issuer registers MCP clients directly.
//! Proxy a registered application with [`OidcProvider`] for discovery or
//! [`OAuthProfile`] for providers that verify tokens through their APIs.

mod azure;
mod descope;
mod oauth;
mod oidc;
mod vendors;
mod verifier;

use fastmcp::{
    AccessToken,
    auth::{AuthProvider, AuthRoute, DynAuthProvider, VerifyError},
    protocol::JsonObject,
};
use fastmcp_auth::{Algorithm, RemoteAuthProvider};
use tokio::sync::watch;

pub use azure::{AzureJwtVerifier, AzureObo, AzureOboError, AzureProvider};
use descope::Discovery;
pub use oauth::OAuthProfile;
pub use oidc::{AwsCognitoTokenVerifier, OidcProvider};
pub use vendors::IntrospectionOverrides;
use verifier::{Check, Verifier};

/// Invalid configuration for a named provider.
#[derive(Debug, thiserror::Error)]
pub enum ConfigError {
    /// A vendor setting is missing or unsupported.
    #[error("{0}")]
    Invalid(&'static str),
    /// The verifier or metadata could not be built.
    #[error(transparent)]
    Auth(#[from] fastmcp_auth::ConfigError),
    /// The discovery client could not be built.
    #[error(transparent)]
    Client(#[from] reqwest::Error),
}

/// A resource server backed by a remote identity provider. Give the result
/// of [`RemoteProviderBuilder::build`] to [`fastmcp::FastMCP::auth`].
#[derive(Debug)]
pub struct RemoteProvider {
    remote: RemoteAuthProvider,
    binding: Option<watch::Sender<String>>,
    check: Check,
    discovery: Option<Discovery>,
}

#[derive(Debug)]
enum ScopeDefault {
    Verifier,
    Required,
    Discover,
}

/// Configures verification and protected resource metadata.
#[derive(Debug)]
#[must_use]
pub struct RemoteProviderBuilder {
    name: &'static str,
    issuer: String,
    metadata: Vec<String>,
    scope_default: ScopeDefault,
    verifier: Verifier,
    algorithm: Option<Algorithm>,
    audiences: Vec<String>,
    base: Option<String>,
    resource_base: Option<String>,
    required: Option<Vec<String>>,
    supported: Option<Vec<String>>,
    resource_name: Option<String>,
    documentation: Option<String>,
    client: Option<reqwest::Client>,
}

impl RemoteProviderBuilder {
    fn new(name: &'static str, issuer: String, verifier: Verifier) -> Self {
        Self {
            name,
            issuer,
            metadata: Vec::new(),
            scope_default: ScopeDefault::Verifier,
            verifier,
            algorithm: None,
            audiences: Vec::new(),
            base: None,
            resource_base: None,
            required: None,
            supported: None,
            resource_name: None,
            documentation: None,
            client: None,
        }
    }

    fn forward(mut self, issuer: &str) -> Self {
        self.metadata
            .push(format!("{issuer}/.well-known/oauth-authorization-server"));
        self
    }

    /// The MCP server's public URL, required.
    pub fn base_url(mut self, url: impl Into<String>) -> Self {
        self.base = Some(url.into());
        self
    }

    /// Override the public base used to advertise the resource and bind
    /// Auth0, `AuthKit` and Authplane audiences.
    pub fn resource_base_url(mut self, url: impl Into<String>) -> Self {
        self.resource_base = Some(url.into());
        self
    }

    /// Require every token to grant these scopes. An explicit empty list
    /// also disables Keycloak's default `openid` and Descope discovery.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// Advertise these scopes instead of the verifier's.
    pub fn scopes_supported<S: Into<String>>(
        mut self,
        scopes: impl IntoIterator<Item = S>,
    ) -> Self {
        self.supported = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// Advertise a human-readable name in resource metadata.
    pub fn resource_name(mut self, name: impl Into<String>) -> Self {
        self.resource_name = Some(name.into());
        self
    }

    /// Advertise a documentation URL in resource metadata.
    pub fn resource_documentation(mut self, url: impl Into<String>) -> Self {
        self.documentation = Some(url.into());
        self
    }

    /// Use this client for metadata, key sets and introspection.
    /// Configure it to refuse redirects.
    pub fn http_client(mut self, client: reqwest::Client) -> Self {
        self.client = Some(client);
        self
    }

    /// Use a custom verifier, which owns all issuer, audience, proof and
    /// token checks. Required scopes still apply at the HTTP layer.
    pub fn verifier(mut self, verifier: impl AuthProvider) -> Self {
        self.verifier = Verifier::Custom(DynAuthProvider::new(verifier));
        self
    }

    /// Set Authplane's or Supabase's signing algorithm to ES256 (the
    /// default) or RS256.
    pub fn algorithm(mut self, algorithm: Algorithm) -> Self {
        self.algorithm = Some(algorithm);
        self
    }

    /// Add a Keycloak audience or override Authplane's resource binding.
    pub fn audience(mut self, audience: impl Into<String>) -> Self {
        self.audiences.push(audience.into());
        self
    }

    /// Build the verifier and metadata routes.
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError`] for invalid URLs or unsupported settings.
    pub fn build(self) -> Result<RemoteProvider, ConfigError> {
        let (verifier, binding, check) = self.verifier.build(
            self.algorithm,
            self.audiences,
            self.required.as_deref(),
            self.client.as_ref(),
        )?;
        let discover = matches!(self.scope_default, ScopeDefault::Discover)
            && self.supported.is_none()
            && self.required.is_none()
            && verifier.scopes_supported().is_empty();
        let mut remote = RemoteAuthProvider::builder(verifier)
            .authorization_server(&self.issuer)
            .authorization_server_name(self.name);
        for url in self.metadata {
            remote = remote.authorization_server_metadata_url(url);
        }
        if let Some(base) = self.base {
            remote = remote.base_url(base);
        }
        if let Some(base) = self.resource_base {
            remote = remote.resource_base_url(base);
        }
        if let Some(required) = self.required {
            if matches!(self.scope_default, ScopeDefault::Required)
                && self.supported.is_none()
                && !required.is_empty()
            {
                remote = remote.scopes_supported(&required);
            }
            remote = remote.required_scopes(required);
        }
        if let Some(supported) = self.supported {
            remote = remote.scopes_supported(supported);
        }
        if let Some(name) = &self.resource_name {
            remote = remote.resource_name(name);
        }
        if let Some(url) = &self.documentation {
            remote = remote.resource_documentation(url);
        }
        if let Some(client) = &self.client {
            remote = remote.http_client(client.clone());
        }
        let remote = remote.build()?;
        let discovery = if discover {
            Some(Discovery::new(
                self.issuer,
                self.resource_name,
                self.documentation,
                self.client,
            )?)
        } else {
            None
        };
        let provider = RemoteProvider {
            remote,
            binding,
            check,
            discovery,
        };
        provider.bind("/mcp");
        Ok(provider)
    }
}

impl RemoteProvider {
    fn bind(&self, path: &str) {
        if let Some(binding) = &self.binding {
            let url = self.remote.resource_url(path).unwrap_or_default();
            binding.send_replace(url);
        }
    }
}

impl AuthProvider for RemoteProvider {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let verified = self.remote.verify_token(token).await?;
        self.check.verify(&verified.claims)?;
        Ok(verified)
    }
    fn required_scopes(&self) -> Vec<String> {
        self.remote.required_scopes()
    }
    fn scopes_supported(&self) -> Vec<String> {
        self.remote.scopes_supported()
    }
    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        self.remote.challenge_scopes(required)
    }
    fn resource_url(&self, path: &str) -> Option<String> {
        self.remote.resource_url(path)
    }
    fn source_descriptor(&self) -> JsonObject {
        self.remote.source_descriptor()
    }
    fn routes(&self, path: &str) -> Vec<AuthRoute> {
        self.bind(path);
        let mut routes = self.remote.routes(path);
        if let (Some(discovery), Some(resource), Some(route)) =
            (&self.discovery, self.resource_url(path), routes.first_mut())
        {
            *route = discovery.route(route, resource);
        }
        routes
    }
}

#[cfg(test)]
mod tests;

#[cfg(doctest)]
#[doc = include_str!("../../../docs/remote-providers.md")]
struct RemoteProviderExamples;
