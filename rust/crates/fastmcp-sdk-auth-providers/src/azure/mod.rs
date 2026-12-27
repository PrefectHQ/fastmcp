//! Microsoft Entra ID and Azure AD B2C application profiles.
mod obo;
mod scopes;

use crate::ConfigError;
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, VerifyError},
    protocol::JsonObject,
};
use fastmcp_auth::JwtVerifier;
use fastmcp_oauth::{OAuthProxy, OAuthProxyBuilder};
pub use obo::{AzureObo, AzureOboError};
use scopes::{Scopes, oidc};

/// A registered Microsoft Entra ID or Azure AD B2C application.
/// Give clients short scope names and configure the application's
/// identifier URI to match the resource registered with Microsoft.
#[must_use]
#[derive(Debug)]
pub struct AzureProvider {
    tenant: String,
    authority: String,
    client: String,
    scopes: Scopes,
    valid: Vec<String>,
    issuer: Option<String>,
    allowed: Vec<String>,
    keys: Option<String>,
    b2c: bool,
    select_account: bool,
}

fn segment(value: &str) -> bool {
    !value.is_empty()
        && value != "."
        && value != ".."
        && value
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'-' | b'_' | b'.'))
}

impl AzureProvider {
    /// Configure a tenant, application ID and short API scope names.
    ///
    /// # Errors
    ///
    /// Returns an error for invalid identifiers or malformed scopes.
    pub fn new<S: Into<String>>(
        tenant: &str,
        client_id: &str,
        scopes: impl IntoIterator<Item = S>,
    ) -> Result<Self, ConfigError> {
        if !segment(tenant) || client_id.trim().is_empty() {
            return Err(ConfigError::Invalid(
                "Azure needs a tenant and an application ID",
            ));
        }
        let valid: Vec<String> = scopes.into_iter().map(Into::into).collect();
        let required: Vec<_> = valid.iter().filter(|s| !oidc(s)).cloned().collect();
        if valid
            .iter()
            .any(|s| s.is_empty() || s.contains(char::is_whitespace))
        {
            return Err(ConfigError::Invalid(
                "Azure scope names must be nonempty and contain no whitespace",
            ));
        }
        Ok(Self {
            tenant: tenant.into(),
            authority: "login.microsoftonline.com".into(),
            client: client_id.into(),
            scopes: Scopes {
                identifier: format!("api://{client_id}"),
                required,
                extra: vec!["offline_access".into()],
            },
            valid,
            issuer: None,
            allowed: Vec::new(),
            keys: None,
            b2c: false,
            select_account: true,
        })
    }

    /// Configure a B2C user flow with the tenant's short name and the
    /// exact issuer of its tokens, including the trailing slash.
    ///
    /// # Errors
    ///
    /// Returns an error if the tenant, policy, issuer, application ID
    /// or API scopes are missing or invalid.
    pub fn b2c<S: Into<String>>(
        tenant: &str,
        policy: &str,
        issuer: &str,
        client_id: &str,
        scopes: impl IntoIterator<Item = S>,
    ) -> Result<Self, ConfigError> {
        if tenant.contains('.') || !segment(policy) || issuer.trim().is_empty() {
            return Err(ConfigError::Invalid(
                "Azure B2C needs a short tenant name, policy and issuer",
            ));
        }
        let mut profile = Self::new(tenant, client_id, scopes)?;
        profile.authority = format!("{tenant}.b2clogin.com");
        profile.tenant = format!("{tenant}.onmicrosoft.com/{policy}");
        profile.scopes.identifier = format!("https://{tenant}.onmicrosoft.com/{client_id}");
        profile.issuer = Some(issuer.into());
        profile.select_account = false;
        profile.b2c = true;
        Ok(profile)
    }

    /// Change the authority host for a sovereign cloud or custom domain.
    ///
    /// # Errors
    ///
    /// Returns an error if the host contains a path or is empty.
    pub fn authority(mut self, host: &str) -> Result<Self, ConfigError> {
        let domain = host
            .strip_prefix("https://")
            .unwrap_or(host)
            .trim_end_matches('/');
        if !segment(domain) {
            return Err(ConfigError::Invalid("Azure needs an authority host"));
        }
        self.authority = domain.into();
        Ok(self)
    }

    /// Override the default Application ID URI.
    pub fn identifier_uri(mut self, uri: &str) -> Self {
        self.scopes.identifier = uri.into();
        self
    }

    /// Require this exact token issuer instead of the tenant's default.
    pub fn token_issuer(mut self, issuer: &str) -> Self {
        self.issuer = Some(issuer.into());
        self
    }

    /// Accept the named tenant IDs through a multi-tenant authority.
    pub fn allowed_tenants<S: Into<String>>(
        mut self,
        tenants: impl IntoIterator<Item = S>,
    ) -> Self {
        self.allowed = tenants.into_iter().map(Into::into).collect();
        self
    }

    /// Override the tenant's signing key set URL.
    pub fn jwks_uri(mut self, uri: &str) -> Self {
        self.keys = Some(uri.into());
        self
    }

    /// Ask for additional permissions during authorization only. The
    /// proxy always requests offline access to enable token refresh.
    pub fn additional_authorize_scopes<S: Into<String>>(
        mut self,
        scopes: impl IntoIterator<Item = S>,
    ) -> Self {
        self.scopes.extra = scopes.into_iter().map(Into::into).collect();
        if !self.scopes.extra.iter().any(|s| s == "offline_access") {
            self.scopes.extra.push("offline_access".into());
        }
        self
    }

    /// Control whether to request Microsoft's account picker.
    pub fn select_account(mut self, enabled: bool) -> Self {
        self.select_account = enabled;
        self
    }

    fn tenant_base(&self) -> String {
        format!("https://{}/{}", self.authority, self.tenant)
    }

    fn issuers(&self) -> Result<Vec<String>, ConfigError> {
        if let Some(issuer) = &self.issuer {
            if issuer.trim().is_empty() {
                return Err(ConfigError::Invalid("Azure needs a nonempty issuer"));
            }
            return Ok(vec![issuer.clone()]);
        }
        if !self.allowed.is_empty() {
            if self.allowed.iter().any(|s| !segment(s)) {
                return Err(ConfigError::Invalid("Azure needs valid tenant IDs"));
            }
            return Ok(self
                .allowed
                .iter()
                .map(|id| format!("https://{}/{id}/v2.0", self.authority))
                .collect());
        }
        if matches!(
            self.tenant.as_str(),
            "organizations" | "common" | "consumers"
        ) {
            return Err(ConfigError::Invalid(
                "A multi-tenant Azure authority needs allowed tenants or a token issuer",
            ));
        }
        Ok(vec![format!("{}/v2.0", self.tenant_base())])
    }

    /// Verify Entra tokens directly and advertise full resource scopes.
    /// Direct verification enforces every configured scope. An empty
    /// list leaves only the signature, issuer, audience and time checks.
    ///
    /// # Errors
    ///
    /// Returns an error for an unpinned multi-tenant issuer or invalid key set.
    pub fn verifier(&self) -> Result<AzureJwtVerifier, ConfigError> {
        let mut scopes = self.scopes.clone();
        scopes.required.clone_from(&self.valid);
        Ok(AzureJwtVerifier {
            jwt: self.jwt(&self.valid)?,
            scopes,
        })
    }

    fn jwt(&self, required: &[String]) -> Result<JwtVerifier, ConfigError> {
        let keys = self
            .keys
            .clone()
            .unwrap_or_else(|| format!("{}/discovery/v2.0/keys", self.tenant_base()));
        let mut builder = JwtVerifier::builder()
            .jwks_uri(keys)
            .audience(&self.client)
            .audience(&self.scopes.identifier)
            .required_scopes(required.to_vec());
        for issuer in self.issuers()? {
            builder = builder.issuer(issuer);
        }
        Ok(builder.build()?)
    }

    /// Configure the OAuth proxy. Set the store and redirects on the returned builder.
    ///
    /// # Errors
    ///
    /// Returns an error for a missing API scope or an invalid verifier.
    pub fn proxy(&self, secret: &str, base_url: &str) -> Result<OAuthProxyBuilder, ConfigError> {
        if self.scopes.required.is_empty() {
            return Err(ConfigError::Invalid(
                "An Azure proxy needs at least one API scope, such as read",
            ));
        }
        let base = self.tenant_base();
        let mut proxy = OAuthProxy::builder(
            format!("{base}/oauth2/v2.0/authorize"),
            format!("{base}/oauth2/v2.0/token"),
            &self.client,
            self.jwt(&self.scopes.required)?,
            base_url,
        )
        .upstream_client_secret(secret)
        .valid_scopes(self.valid.clone())
        .forward_resource(false)
        .hooks(self.scopes.clone());
        if self.select_account {
            proxy = proxy.extra_authorize_param("prompt", "select_account");
        }
        Ok(proxy)
    }

    /// Build a client for delegated API calls. Reuse it across requests.
    ///
    /// # Errors
    ///
    /// B2C does not support delegation. Entra requires an app secret.
    pub fn on_behalf_of(&self, secret: &str) -> Result<AzureObo, ConfigError> {
        if self.b2c || secret.is_empty() {
            return Err(ConfigError::Invalid(
                "Delegation requires an Entra application with a secret",
            ));
        }
        AzureObo::new(
            format!("{}/oauth2/v2.0/token", self.tenant_base()),
            &self.client,
            secret,
        )
    }
}

/// Checks the issuer, signing keys, audience and short API scopes, and
/// advertises fully qualified scopes to clients.
#[derive(Debug)]
pub struct AzureJwtVerifier {
    jwt: JwtVerifier,
    scopes: Scopes,
}

impl AuthProvider for AzureJwtVerifier {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        self.jwt.verify_token(token).await
    }
    fn required_scopes(&self) -> Vec<String> {
        self.jwt.required_scopes()
    }
    fn scopes_supported(&self) -> Vec<String> {
        self.challenge_scopes(None)
    }
    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        self.scopes
            .prefix(required.unwrap_or(&self.scopes.required))
    }
    fn source_descriptor(&self) -> JsonObject {
        self.jwt.source_descriptor()
    }
}
