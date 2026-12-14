//! OIDC providers backed by a registered application.
use crate::ConfigError;
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, DynAuthProvider, VerifyError},
    protocol::JsonObject,
};
use fastmcp_oauth::{DiscoveryOptions, OAuthProxyBuilder, OidcProxyBuilder};
use serde_json::Value;

/// A proxy profile for the application registered with an OIDC issuer.
/// [Discover](Self::discover) its endpoints, then finish configuring the
/// proxy's secret, client redirects, consent and storage.
#[derive(Debug)]
#[must_use]
pub struct OidcProvider {
    config_url: String,
    vendor: Vendor,
    scopes: Vec<String>,
    options: DiscoveryOptions,
    verifier: Option<DynAuthProvider>,
}

#[derive(Debug)]
enum Vendor {
    Auth0(String),
    Cognito,
    Oracle(Option<String>),
}

impl OidcProvider {
    fn new(url: &str, vendor: Vendor) -> Self {
        Self {
            config_url: url.into(),
            vendor,
            scopes: vec!["openid".into()],
            options: DiscoveryOptions::new(),
            verifier: None,
        }
    }

    /// An Auth0 application with a fixed client ID. For Auth0's dynamic
    /// registration, use [`crate::RemoteProvider::auth0_mcp`].
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError`] if the API audience is empty.
    pub fn auth0(config_url: &str, audience: &str) -> Result<Self, ConfigError> {
        if audience.trim().is_empty() {
            return Err(ConfigError::Invalid("Auth0 requires an API audience"));
        }
        Ok(Self::new(config_url, Vendor::Auth0(audience.into())))
    }

    /// A Cognito pool. The default region is `eu-central-1`.
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError`] for an empty or malformed pool ID or region.
    pub fn aws_cognito(pool: &str, region: Option<&str>) -> Result<Self, ConfigError> {
        let region = region.unwrap_or("eu-central-1");
        if pool.is_empty()
            || !pool
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-')
        {
            return Err(ConfigError::Invalid("Cognito requires a user pool ID"));
        }
        if region.is_empty()
            || !region
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-')
        {
            return Err(ConfigError::Invalid("Invalid Cognito region"));
        }
        Ok(Self::aws_cognito_at(&format!(
            "https://cognito-idp.{region}.amazonaws.com/{pool}/.well-known/openid-configuration"
        )))
    }

    /// A Cognito pool with an explicit discovery URL.
    pub fn aws_cognito_at(config_url: &str) -> Self {
        Self::new(config_url, Vendor::Cognito)
    }

    /// An Oracle Cloud Infrastructure IAM identity domain. Set the API
    /// audience when the domain issues audience-bound access tokens.
    pub fn oci(config_url: &str, audience: Option<&str>) -> Self {
        Self::new(
            config_url,
            Vendor::Oracle(audience.filter(|s| !s.is_empty()).map(str::to_owned)),
        )
    }

    /// The URL the profile will fetch at discovery.
    pub fn config_url(&self) -> &str {
        &self.config_url
    }

    /// Require these scopes in place of `openid` with the default verifier.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.scopes = scopes.into_iter().map(Into::into).collect();
        self
    }

    /// Set the discovery timeout, client and document checks.
    pub fn discovery(mut self, options: DiscoveryOptions) -> Self {
        self.options = options;
        self
    }

    /// Replace all upstream checks, including required scopes and Cognito
    /// client binding. The replacement must enforce those checks itself.
    pub fn verifier(mut self, verifier: impl AuthProvider) -> Self {
        self.verifier = Some(DynAuthProvider::new(verifier));
        self
    }

    /// Discover the upstream application and configure its verifier.
    /// `base_url` is the public URL of the MCP server.
    ///
    /// # Errors
    ///
    /// Returns [`fastmcp_oauth::ConfigError`] for failed discovery or an
    /// invalid issuer, key set or endpoint.
    pub async fn discover(
        self,
        client_id: &str,
        base_url: &str,
    ) -> Result<OAuthProxyBuilder, fastmcp_oauth::ConfigError> {
        let mut options = self.options;
        let mut builder = OidcProxyBuilder::new(&self.config_url, client_id, base_url);
        let bind_client = matches!(self.vendor, Vendor::Cognito) && self.verifier.is_none();
        match self.vendor {
            Vendor::Auth0(audience) => builder = builder.audience(audience),
            Vendor::Oracle(audience) => {
                options = oracle_discovery(&self.config_url, options);
                if let Some(audience) = audience {
                    builder = builder.audience(audience);
                }
            }
            Vendor::Cognito => {}
        }
        builder = match self.verifier {
            Some(verifier) => builder.verifier(verifier),
            None => builder.required_scopes(self.scopes),
        };
        let proxy = builder.discovery(options).discover().await?;
        if bind_client {
            return Ok(proxy.map_verifier(|jwt| AwsCognitoTokenVerifier::new(jwt, [client_id])));
        }
        Ok(proxy)
    }
}

// Hosted domains all publish the same issuer. JWT verification still
// checks that issuer with the domain's own signing keys.
fn oracle_discovery(config_url: &str, options: DiscoveryOptions) -> DiscoveryOptions {
    if oracle_domain(config_url) {
        options.skip_issuer_check(true)
    } else {
        options
    }
}

fn oracle_domain(config_url: &str) -> bool {
    reqwest::Url::parse(config_url).is_ok_and(|url| {
        url.scheme() == "https"
            && url
                .host_str()
                .is_some_and(|host| host.ends_with(".identity.oraclecloud.com"))
    })
}

/// Checks the `client_id` claim of a verified Cognito access token and
/// exposes only the subject, username and Cognito groups as claims.
#[derive(Debug)]
pub struct AwsCognitoTokenVerifier {
    jwt: DynAuthProvider,
    clients: Vec<String>,
}

impl AwsCognitoTokenVerifier {
    /// Wrap an issuer and signature verifier with no audience restriction.
    /// Cognito identifies the app by `client_id`. An empty list accepts any
    /// app in the pool.
    pub fn new<S: Into<String>>(
        jwt: impl AuthProvider,
        clients: impl IntoIterator<Item = S>,
    ) -> Self {
        Self {
            jwt: DynAuthProvider::new(jwt),
            clients: clients.into_iter().map(Into::into).collect(),
        }
    }
}

impl AuthProvider for AwsCognitoTokenVerifier {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let mut verified = self.jwt.verify_token(token).await?;
        let claims = &mut verified.claims;
        let client = claims.get("client_id").and_then(Value::as_str);
        if !self.clients.is_empty() && !self.clients.iter().any(|id| Some(id.as_str()) == client) {
            return Err(VerifyError::invalid("Cognito app client mismatch"));
        }
        let sub = claims.remove("sub").unwrap_or_default();
        let username = claims.remove("username").unwrap_or_default();
        let groups = claims
            .remove("cognito:groups")
            .unwrap_or(Value::Array(Vec::new()));
        *claims = JsonObject::from_iter([
            ("sub".into(), sub),
            ("username".into(), username),
            ("cognito:groups".into(), groups),
        ]);
        Ok(verified)
    }

    fn required_scopes(&self) -> Vec<String> {
        self.jwt.required_scopes()
    }

    fn source_descriptor(&self) -> JsonObject {
        self.jwt.source_descriptor()
    }
}

#[cfg(test)]
mod tests {
    use super::oracle_domain;
    use rstest::rstest;

    #[rstest]
    #[case(
        "https://domain.identity.oraclecloud.com/.well-known/openid-configuration",
        true
    )]
    #[case("https://DOMAIN.IDENTITY.ORACLECLOUD.COM", true)]
    #[case("https://custom.example.com", false)]
    #[case("http://domain.identity.oraclecloud.com", false)]
    #[case("https://domain.identity.oraclecloud.com.example.com", false)]
    fn only_hosted_identity_domains_share_an_issuer(#[case] url: &str, #[case] expected: bool) {
        assert_eq!(oracle_domain(url), expected);
    }

    #[rstest]
    #[case("https://domain.identity.oraclecloud.com", true)]
    #[case("https://custom.example.com", false)]
    #[tokio::test]
    async fn an_oracle_issuer_on_a_different_host(#[case] domain: &str, #[case] accepted: bool) {
        use axum::{Router, routing::get};
        use fastmcp_oauth::{DiscoveryOptions, OidcConfiguration};
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!(
            "http://{}/.well-known/openid-configuration",
            listener.local_addr().unwrap()
        );
        let app = Router::new().route(
            "/.well-known/openid-configuration",
            get(|| async { include_str!("../tests/fixtures/oci.json") }),
        );
        let server = tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        let options = super::oracle_discovery(domain, DiscoveryOptions::new());
        let result = OidcConfiguration::fetch(&url, &options).await;
        server.abort();
        assert_eq!(result.is_ok(), accepted);
    }
}
