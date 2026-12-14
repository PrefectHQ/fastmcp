//! OAuth applications that check opaque access tokens with the upstream API.

mod api;
mod domains;
mod github;
mod identity;
mod social;

use crate::ConfigError;
use api::Verifier;
use fastmcp::auth::{AuthProvider, DynAuthProvider};
use fastmcp_auth::TokenCache;
use fastmcp_oauth::{OAuthProxy, OAuthProxyBuilder, ProxyHooks};
use std::time::Duration;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Vendor {
    GitHub,
    Google,
    Discord,
    HuggingFace,
    Clerk,
    WorkOs,
}

/// Settings for an OAuth proxy with a registered application. Give
/// [`Self::proxy`] the upstream credentials, then configure the returned
/// [`OAuthProxyBuilder`]'s store, redirects and consent.
#[must_use]
#[derive(Debug)]
pub struct OAuthProfile {
    vendor: Vendor,
    authorize: String,
    token: String,
    primary: String,
    secondary: String,
    required: Option<Vec<String>>,
    valid: Option<Vec<String>>,
    audiences: Option<Vec<String>>,
    timeout: Duration,
    cache: Option<TokenCache>,
    custom: Option<DynAuthProvider>,
}

impl OAuthProfile {
    fn new(vendor: Vendor, authorize: &str, token: &str, primary: &str, secondary: &str) -> Self {
        Self {
            vendor,
            authorize: authorize.into(),
            token: token.into(),
            primary: primary.into(),
            secondary: secondary.into(),
            required: None,
            valid: None,
            audiences: None,
            timeout: Duration::from_secs(10),
            cache: None,
            custom: None,
        }
    }

    /// A GitHub OAuth application. Requires `user` by default.
    pub fn github() -> Self {
        Self::new(
            Vendor::GitHub,
            "https://github.com/login/oauth/authorize",
            "https://github.com/login/oauth/access_token",
            "https://api.github.com/user",
            "https://api.github.com/user/repos",
        )
    }

    /// A Google application. Defaults to `openid`, offline access and a
    /// consent prompt so Google can return a refresh token.
    pub fn google() -> Self {
        Self::new(
            Vendor::Google,
            "https://accounts.google.com/o/oauth2/v2/auth",
            "https://oauth2.googleapis.com/token",
            "https://oauth2.googleapis.com/tokeninfo",
            "https://www.googleapis.com/oauth2/v2/userinfo",
        )
    }

    /// A Discord application. Requires `identify` by default.
    pub fn discord() -> Self {
        Self::new(
            Vendor::Discord,
            "https://discord.com/oauth2/authorize",
            "https://discord.com/api/oauth2/token",
            "https://discord.com/api/oauth2/@me",
            "",
        )
    }

    /// A Hugging Face application. Checks `openid` and `profile` on the
    /// upstream grant by default.
    pub fn hugging_face() -> Self {
        Self::new(
            Vendor::HuggingFace,
            "https://huggingface.co/oauth/authorize",
            "https://huggingface.co/oauth/token",
            "https://huggingface.co/oauth/userinfo",
            "https://huggingface.co/api/whoami-v2",
        )
    }

    /// A Clerk application. Requires `openid`, `email` and `profile`.
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError`] for an empty domain.
    pub fn clerk(domain: &str) -> Result<Self, ConfigError> {
        let host = domain
            .trim_start_matches("https://")
            .trim_start_matches("http://")
            .trim_end_matches('/');
        if host.is_empty() {
            return Err(ConfigError::Invalid("Clerk requires a domain"));
        }
        let base = format!("https://{host}/oauth");
        Ok(Self::new(
            Vendor::Clerk,
            &format!("{base}/authorize"),
            &format!("{base}/token"),
            &format!("{base}/token_info"),
            &format!("{base}/userinfo"),
        ))
    }

    /// A `WorkOS` application on an `AuthKit` domain. No required scopes by default.
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError`] for an empty domain.
    pub fn workos(domain: &str) -> Result<Self, ConfigError> {
        let domain = domain.trim_end_matches('/');
        if domain.is_empty() {
            return Err(ConfigError::Invalid("WorkOS requires an AuthKit domain"));
        }
        let scheme = if domain.starts_with("https://") || domain.starts_with("http://") {
            ""
        } else {
            "https://"
        };
        let base = format!("{scheme}{domain}/oauth2");
        Ok(Self::new(
            Vendor::WorkOs,
            &format!("{base}/authorize"),
            &format!("{base}/token"),
            &format!("{base}/userinfo"),
            "",
        ))
    }

    /// The upstream authorization endpoint.
    pub fn authorization_endpoint(&self) -> &str {
        &self.authorize
    }

    /// The upstream token endpoint.
    pub fn token_endpoint(&self) -> &str {
        &self.token
    }

    /// Set both upstream OAuth endpoints for a trusted installation.
    pub fn endpoints(mut self, authorize: &str, token: &str) -> Self {
        self.authorize = authorize.into();
        self.token = token.into();
        self
    }

    /// Set trusted API endpoints for the verifier. The second URL handles
    /// additional scopes or user data. Discord and `WorkOS` ignore it.
    pub fn verification_endpoints(mut self, primary: &str, secondary: &str) -> Self {
        self.primary = primary.into();
        self.secondary = secondary.into();
        self
    }

    /// Override the required scopes. Google expands `email` and `profile`.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required = Some(
            self.vendor
                .normalize(scopes.into_iter().map(Into::into).collect()),
        );
        self
    }

    /// Advertise these scopes to clients, expanding Google's aliases.
    pub fn valid_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.valid = Some(
            self.vendor
                .normalize(scopes.into_iter().map(Into::into).collect()),
        );
        self
    }

    /// Set accepted Google client IDs. The default is the upstream app.
    /// An explicit empty list permits any nonempty Google audience.
    pub fn audiences<S: Into<String>>(mut self, ids: impl IntoIterator<Item = S>) -> Self {
        self.audiences = Some(ids.into_iter().map(Into::into).collect());
        self
    }

    /// Bound each verification request. Defaults to ten seconds.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    /// Cache successful GitHub and Google checks. A zero TTL disables
    /// caching, and a zero capacity selects 10,000 entries.
    pub fn cache(mut self, ttl: Duration, max_entries: usize) -> Self {
        if matches!(self.vendor, Vendor::GitHub | Vendor::Google) && !ttl.is_zero() {
            self.cache = Some(TokenCache::new(ttl, max_entries));
        } else {
            self.cache = None;
        }
        self
    }

    /// Use a custom verifier that owns all upstream token checks.
    pub fn verifier(mut self, verifier: impl AuthProvider) -> Self {
        self.custom = Some(DynAuthProvider::new(verifier));
        self
    }

    /// Build the API verifier alone. Only explicitly configured scopes
    /// apply. GitHub, `WorkOS` and Hugging Face cannot identify the app
    /// from their user endpoints. Use a proxy to bind grants to an app.
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError`] for missing Discord client IDs or HTTP client errors.
    pub fn token_verifier(
        self,
        client_id: &str,
        secret: Option<&str>,
    ) -> Result<DynAuthProvider, ConfigError> {
        if let Some(custom) = self.custom {
            return Ok(custom);
        }
        if self.vendor == Vendor::Discord && client_id.is_empty() {
            return Err(ConfigError::Invalid("Discord requires a client ID"));
        }
        let client = reqwest::Client::builder()
            .redirect(reqwest::redirect::Policy::none())
            .timeout(self.timeout)
            .build()?;
        let audiences = self.audiences.unwrap_or_else(|| {
            if client_id.is_empty() {
                Vec::new()
            } else {
                vec![client_id.to_owned()]
            }
        });
        Ok(DynAuthProvider::new(Verifier {
            vendor: self.vendor,
            client,
            primary: self.primary,
            secondary: self.secondary,
            required: self.required.unwrap_or_default(),
            token_cache: self.cache,
            audiences,
            client_id: client_id.into(),
            secret: secret
                .filter(|secret| self.vendor == Vendor::Clerk && !secret.is_empty())
                .map(str::to_owned),
        }))
    }

    /// Set up the registered app and API verifier. Attach the proxy's
    /// store before building it. Configure the secret here so Clerk uses
    /// it for both introspection and code exchange.
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError`] if the app ID is empty or the verifier cannot be built.
    pub fn proxy(
        mut self,
        client_id: &str,
        secret: Option<&str>,
        base_url: &str,
    ) -> Result<OAuthProxyBuilder, ConfigError> {
        if client_id.is_empty() {
            return Err(ConfigError::Invalid("An upstream client ID is required"));
        }
        let vendor = self.vendor;
        let secret = secret.filter(|secret| !secret.is_empty());
        let required = self.required.take().unwrap_or_else(|| vendor.defaults());
        let from_grant = matches!(vendor, Vendor::WorkOs | Vendor::HuggingFace);
        if !from_grant {
            self.required = Some(required.clone());
        }
        let valid = self.valid.take();
        let authorize = std::mem::take(&mut self.authorize);
        let token = std::mem::take(&mut self.token);
        let verifier = self.token_verifier(client_id, secret)?;
        let mut proxy = OAuthProxy::builder(authorize, token, client_id, verifier, base_url);
        if let Some(secret) = secret {
            proxy = proxy.upstream_client_secret(secret);
        }
        if let Some(valid) = valid {
            proxy = proxy.valid_scopes(valid);
        }
        if from_grant {
            proxy = proxy.required_scopes(required).hooks(GrantScopes);
        }
        if vendor == Vendor::Google {
            proxy = proxy
                .extra_authorize_param("access_type", "offline")
                .extra_authorize_param("prompt", "consent");
        }
        Ok(proxy)
    }
}

impl Vendor {
    fn defaults(self) -> Vec<String> {
        let scopes: &[&str] = match self {
            Self::GitHub => &["user"],
            Self::Google => &["openid"],
            Self::Discord => &["identify"],
            Self::HuggingFace => &["openid", "profile"],
            Self::Clerk => &["openid", "email", "profile"],
            Self::WorkOs => &[],
        };
        scopes.iter().copied().map(str::to_owned).collect()
    }

    fn normalize(self, mut scopes: Vec<String>) -> Vec<String> {
        if self == Self::Google {
            for scope in &mut scopes {
                if matches!(scope.as_str(), "email" | "profile") {
                    *scope = format!("https://www.googleapis.com/auth/userinfo.{scope}");
                }
            }
        }
        scopes
    }
}

// Userinfo need not report the scopes of the grant. The proxy keeps those
// scopes through refresh and checks them against the grant itself.
struct GrantScopes;

impl ProxyHooks for GrantScopes {
    fn uses_alternate_verification(&self) -> bool {
        true
    }
}
