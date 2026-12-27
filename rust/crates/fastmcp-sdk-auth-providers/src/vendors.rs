//! Vendor-specific URLs and defaults.

use std::time::Duration;

use fastmcp_auth::{IntrospectionTokenVerifier, JwtVerifier};
use fastmcp_oauth::OidcConfiguration;

use crate::{
    ConfigError, RemoteProvider, RemoteProviderBuilder, ScopeDefault,
    verifier::{JwtKind, Verifier},
};

/// `PropelAuth` token introspection settings. Zero cache TTL disables caching.
#[derive(Debug, Clone)]
pub struct IntrospectionOverrides {
    /// The exact RFC 8707 resource string required in `aud`, if any.
    pub resource: Option<String>,
    /// How long to wait for introspection. Defaults to ten seconds.
    pub timeout: Duration,
    /// How long to keep successful results. Defaults to zero.
    pub cache_ttl: Duration,
    /// How many successful results to keep. Zero selects the verifier default.
    pub max_cache_size: usize,
}

impl Default for IntrospectionOverrides {
    fn default() -> Self {
        Self {
            resource: None,
            timeout: Duration::from_secs(10),
            cache_ttl: Duration::ZERO,
            max_cache_size: 0,
        }
    }
}

impl RemoteProvider {
    /// Keycloak realm URL. Requires `openid` by default. Configure the
    /// server's audience with [`RemoteProviderBuilder::audience`].
    pub fn keycloak(realm: &str) -> RemoteProviderBuilder {
        let issuer = realm.trim_end_matches('/');
        let jwt = JwtVerifier::builder()
            .issuer(issuer)
            .jwks_uri(format!("{issuer}/protocol/openid-connect/certs"));
        RemoteProviderBuilder::new(
            "Keycloak",
            issuer.into(),
            Verifier::Jwt(jwt, JwtKind::Keycloak),
        )
    }

    /// `WorkOS` `AuthKit` domain. The audience is the mounted resource URL.
    pub fn authkit(domain: &str) -> RemoteProviderBuilder {
        let issuer = domain.trim_end_matches('/');
        let jwt = JwtVerifier::builder()
            .issuer(issuer)
            .jwks_uri(format!("{issuer}/oauth2/jwks"));
        RemoteProviderBuilder::new("AuthKit", issuer.into(), Verifier::Jwt(jwt, JwtKind::Bound))
            .forward(issuer)
    }

    /// Auth0 MCP from a trusted [`OidcConfiguration::fetch`] result.
    /// The JWT issuer retains its trailing slash. Metadata omits it.
    ///
    /// # Errors
    ///
    /// The document must name an issuer and signing key set.
    pub fn auth0_mcp(config: &OidcConfiguration) -> Result<RemoteProviderBuilder, ConfigError> {
        let issuer = config
            .issuer
            .as_deref()
            .filter(|s| !s.is_empty())
            .ok_or(ConfigError::Invalid("missing Auth0 issuer"))?;
        let keys = config
            .jwks_uri
            .as_deref()
            .filter(|s| !s.is_empty())
            .ok_or(ConfigError::Invalid("missing Auth0 jwks_uri"))?;
        let jwt = JwtVerifier::builder()
            .issuer(issuer)
            .jwks_uri(keys)
            .permissions_claim("permissions");
        let issuer = issuer.trim_end_matches('/');
        Ok(
            RemoteProviderBuilder::new("Auth0", issuer.into(), Verifier::Jwt(jwt, JwtKind::Bound))
                .forward(issuer),
        )
    }

    /// Authplane issuer. Requires the mounted resource URL as audience by
    /// default. The bearer verifier rejects proof-bound tokens.
    pub fn authplane(issuer: &str) -> RemoteProviderBuilder {
        let issuer = issuer.trim_end_matches('/');
        let jwt = JwtVerifier::builder()
            .issuer(issuer)
            .jwks_uri(format!("{issuer}/.well-known/jwks.json"));
        let mut builder = RemoteProviderBuilder::new(
            "Authplane",
            issuer.into(),
            Verifier::Jwt(jwt, JwtKind::Authplane),
        );
        builder.scope_default = ScopeDefault::Required;
        builder
    }

    /// Supabase project with the standard `/auth/v1` Auth route.
    pub fn supabase(project: &str) -> RemoteProviderBuilder {
        Self::supabase_at(project, "auth/v1")
    }

    /// Supabase project with a custom Auth route. The audience is
    /// `authenticated`, which does not distinguish individual servers.
    pub fn supabase_at(project: &str, route: &str) -> RemoteProviderBuilder {
        let issuer = format!(
            "{}/{}",
            project.trim_end_matches('/'),
            route.trim_matches('/')
        );
        let jwt = JwtVerifier::builder()
            .issuer(&issuer)
            .jwks_uri(format!("{issuer}/.well-known/jwks.json"))
            .audience("authenticated");
        RemoteProviderBuilder::new(
            "Supabase",
            issuer.clone(),
            Verifier::Jwt(jwt, JwtKind::Supabase),
        )
        .forward(&issuer)
    }

    /// Scalekit environment and registered MCP resource ID.
    ///
    /// # Errors
    ///
    /// The resource ID must be a single nonempty path segment.
    pub fn scalekit(environment: &str, id: &str) -> Result<RemoteProviderBuilder, ConfigError> {
        check_id(id)?;
        let environment = environment.trim_end_matches('/');
        let resource = format!("{environment}/resources/{id}");
        let jwt = JwtVerifier::builder()
            .issuer(environment)
            .issuer(&resource)
            .jwks_uri(format!("{environment}/keys"))
            .audience(id);
        let mut builder =
            RemoteProviderBuilder::new("Scalekit", resource, Verifier::Jwt(jwt, JwtKind::Fixed));
        builder.metadata.push(format!(
            "{environment}/.well-known/oauth-authorization-server/resources/{id}"
        ));
        Ok(builder)
    }

    /// `PropelAuth` Auth URL and introspection credentials, with no caching.
    ///
    /// # Errors
    ///
    /// Both credentials are required.
    pub fn propelauth(
        auth_url: &str,
        id: &str,
        secret: &str,
    ) -> Result<RemoteProviderBuilder, ConfigError> {
        Self::propelauth_with(auth_url, id, secret, IntrospectionOverrides::default())
    }

    /// `PropelAuth` with a resource check, timeout and cache settings.
    ///
    /// # Errors
    ///
    /// Both credentials are required.
    pub fn propelauth_with(
        auth_url: &str,
        id: &str,
        secret: &str,
        options: IntrospectionOverrides,
    ) -> Result<RemoteProviderBuilder, ConfigError> {
        if id.is_empty() || secret.is_empty() {
            return Err(ConfigError::Invalid(
                "missing PropelAuth introspection credentials",
            ));
        }
        let auth = auth_url.trim_end_matches('/');
        let issuer = format!("{auth}/oauth/2.1");
        let mut introspection =
            IntrospectionTokenVerifier::builder(format!("{issuer}/introspect"), id, secret)
                .timeout(options.timeout)
                .cache_ttl(options.cache_ttl)
                .max_cache_size(options.max_cache_size);
        if let Some(resource) = &options.resource {
            introspection = introspection.audience(resource);
        }
        let mut builder = RemoteProviderBuilder::new(
            "PropelAuth",
            issuer,
            Verifier::Introspection(introspection, options.resource),
        );
        builder.metadata.push(format!(
            "{auth}/.well-known/oauth-authorization-server/oauth/2.1"
        ));
        Ok(builder)
    }
}

pub(super) fn check_id(id: &str) -> Result<(), ConfigError> {
    if id.is_empty() || matches!(id, "." | "..") || id.contains(['/', '?', '#', '\\', '%']) {
        return Err(ConfigError::Invalid(
            "expected a nonempty project or resource ID",
        ));
    }
    Ok(())
}
