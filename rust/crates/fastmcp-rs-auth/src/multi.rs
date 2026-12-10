//! [`MultiAuth`], the port of Python `FastMCP`'s `MultiAuth`.

use std::fmt::Write as _;

use fastmcp::{
    AccessToken,
    auth::{AuthProvider, AuthRoute, DynAuthProvider, VerifyError},
};
use serde_json::Value;
use sha2::{Digest, Sha256};

use crate::{ConfigError, python, url::BaseUrls};

/// The ID a [`MultiAuth`] gives a source that has none: `configured:` and
/// the SHA-256 of the provider's
/// [`source_descriptor`](AuthProvider::source_descriptor) as sorted,
/// compact JSON, which matches Python `FastMCP`'s ID for the same
/// configuration.  A provider whose descriptor is empty is named by its
/// type.
pub fn source_id(provider: &impl AuthProvider) -> String {
    let mut descriptor = provider.source_descriptor();
    if descriptor.is_empty() {
        let name = std::any::type_name_of_val(provider);
        descriptor.insert("provider".into(), name.into());
    }
    let digest = Sha256::digest(python::json(&Value::Object(descriptor)));
    digest
        .iter()
        .fold("configured:".to_owned(), |mut id, byte| {
            let _ = write!(id, "{byte:02x}");
            id
        })
}

/// A source that a [`MultiAuth`] tries, with the ID that names it in the
/// client IDs it verifies.
#[derive(Debug)]
struct Source {
    id: String,
    provider: DynAuthProvider,
}

/// Accepts tokens from several sources: an optional server, such as an
/// OAuth proxy for people, and verifiers, such as a
/// [`JwtVerifier`](crate::JwtVerifier) for machine clients.  It is Python
/// `FastMCP`'s `MultiAuth`.
///
/// The first source that verifies a token wins, and the client ID it
/// reports is qualified with the source, as the compact JSON list of the
/// source ID, the client ID, the issuer, and the subject, so two sources
/// cannot present the same principal.  The unqualified client ID is in
/// [`AccessToken::original_client_id`].  When no source verifies the
/// token, the first [`VerifyError::Unavailable`] is returned, so the
/// request gets 500 rather than 401.  Only a custom provider returns it:
/// the verifiers in this crate refuse a token they cannot check.
///
/// ```
/// use fastmcp_auth::{JwtVerifier, MultiAuth, StaticToken, StaticTokenVerifier};
///
/// let machines = JwtVerifier::builder()
///     .jwks_uri("https://machines.example.com/jwks.json")
///     .issuer("https://machines.example.com")
///     .build()?;
/// let developers = StaticTokenVerifier::new([("dev", StaticToken::new("dev", ["read"]))]);
/// let auth = MultiAuth::builder()
///     .verifier(machines)
///     .named_verifier("developers", developers)
///     .build()?;
/// # Ok::<(), fastmcp_auth::ConfigError>(())
/// ```
#[derive(Debug)]
pub struct MultiAuth {
    server: Option<DynAuthProvider>,
    verifiers: Vec<DynAuthProvider>,
    sources: Vec<Source>,
    required_override: Option<Vec<String>>,
    required_scopes: Vec<String>,
    urls: BaseUrls,
}

/// Configures a [`MultiAuth`].  Give a server, at least one verifier, or
/// both.
#[derive(Debug, Default)]
#[must_use]
pub struct MultiAuthBuilder {
    server: Option<(Option<String>, DynAuthProvider)>,
    verifiers: Vec<(Option<String>, DynAuthProvider)>,
    urls: BaseUrls,
    required_scopes: Option<Vec<String>>,
}

impl MultiAuthBuilder {
    /// The server, which is tried first and serves the routes and the
    /// OAuth metadata, with an ID derived from its configuration.
    pub fn server(mut self, server: impl AuthProvider) -> Self {
        self.server = Some((None, DynAuthProvider::new(server)));
        self
    }

    /// The server, named `id` in the client IDs it verifies.
    pub fn named_server(mut self, id: impl Into<String>, server: impl AuthProvider) -> Self {
        self.server = Some((Some(id.into()), DynAuthProvider::new(server)));
        self
    }

    /// Adds a verifier, tried after the server and the verifiers before it,
    /// with an ID derived from its configuration.
    pub fn verifier(mut self, verifier: impl AuthProvider) -> Self {
        self.verifiers.push((None, DynAuthProvider::new(verifier)));
        self
    }

    /// Adds a verifier named `id` in the client IDs it verifies.
    pub fn named_verifier(mut self, id: impl Into<String>, verifier: impl AuthProvider) -> Self {
        self.verifiers
            .push((Some(id.into()), DynAuthProvider::new(verifier)));
        self
    }

    /// The base URL that builds the resource URL in the challenge.  Set it
    /// on the server instead when it serves metadata, so the two agree.
    pub fn base_url(mut self, url: impl Into<String>) -> Self {
        self.urls.base_url = Some(url.into());
        self
    }

    /// The base of the resource URL, in place of the base URL.
    pub fn resource_base_url(mut self, url: impl Into<String>) -> Self {
        self.urls.resource_base_url = Some(url.into());
        self
    }

    /// The scopes every request needs, in place of the server's, or none
    /// without a server.  Each verifier still checks its own.
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = Some(scopes.into_iter().map(Into::into).collect());
        self
    }

    /// The provider.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] with no source, a base URL that is not an http or
    /// https URL, or source IDs that are blank, padded with whitespace, or
    /// repeated.
    pub fn build(self) -> Result<MultiAuth, ConfigError> {
        if self.server.is_none() && self.verifiers.is_empty() {
            return Err(ConfigError::new(
                "MultiAuth requires at least a server or one verifier",
            ));
        }
        self.urls.check()?;
        let source = |(id, provider): (Option<String>, DynAuthProvider)| Source {
            id: id.unwrap_or_else(|| source_id(&provider)),
            provider,
        };
        let server = self.server.map(source);
        let verifiers: Vec<Source> = self.verifiers.into_iter().map(source).collect();
        let mut ids: Vec<&str> = Vec::new();
        for Source { id, .. } in server.iter().chain(&verifiers) {
            if id.trim().is_empty() || id.trim() != id {
                return Err(ConfigError::new(
                    "MultiAuth source IDs must be nonempty strings without outer whitespace",
                ));
            }
            if ids.contains(&id.as_str()) {
                return Err(ConfigError::new(
                    "MultiAuth source IDs must be unique; name each distinct source explicitly",
                ));
            }
            ids.push(id);
        }
        let server_required = server.as_ref().map(|s| s.provider.required_scopes());
        let required_scopes = self
            .required_scopes
            .clone()
            .or(server_required)
            .unwrap_or_default();
        Ok(MultiAuth {
            server: server.as_ref().map(|s| s.provider.clone()),
            verifiers: verifiers.iter().map(|s| s.provider.clone()).collect(),
            sources: server.into_iter().chain(verifiers).collect(),
            required_override: self.required_scopes,
            required_scopes,
            urls: self.urls,
        })
    }
}

impl MultiAuth {
    /// A builder for a provider.
    pub fn builder() -> MultiAuthBuilder {
        MultiAuthBuilder::default()
    }
}

impl AuthProvider for MultiAuth {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let mut unavailable = None;
        for source in &self.sources {
            match source.provider.verify_token(token).await {
                Ok(verified) => {
                    if let Some(qualified) = qualify(source, verified) {
                        return Ok(qualified);
                    }
                }
                Err(VerifyError::Invalid(reason)) => {
                    tracing::debug!(source = source.id, reason, "a source refused the token");
                }
                Err(error) => {
                    unavailable.get_or_insert(error);
                }
            }
        }
        Err(unavailable.unwrap_or_else(|| VerifyError::invalid("no source verified the token")))
    }

    fn required_scopes(&self) -> Vec<String> {
        self.required_scopes.clone()
    }

    /// The server's, or the required scopes without a server.
    fn scopes_supported(&self) -> Vec<String> {
        let server = self.server.as_ref().map(AuthProvider::scopes_supported);
        server.unwrap_or_else(|| self.required_scopes.clone())
    }

    /// Asks the server, or the only verifier, to choose the scopes, and
    /// otherwise returns the required scopes.
    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        let required = required.or(self.required_override.as_deref());
        if let Some(server) = &self.server {
            return server.challenge_scopes(required);
        }
        if let [only] = &self.verifiers[..] {
            return only.challenge_scopes(required);
        }
        required.map_or_else(|| self.required_scopes.clone(), <[String]>::to_vec)
    }

    /// The resource URL from the base URLs, or without them, the server's.
    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        let unset = self.urls.base_url.is_none() && self.urls.resource_base_url.is_none();
        match &self.server {
            Some(server) if unset => server.resource_url(mcp_path),
            _ => self.urls.resource_url(mcp_path),
        }
    }

    /// The server's routes, or none without a server.
    fn routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        let routes = self.server.as_ref().map(|server| server.routes(mcp_path));
        routes.unwrap_or_default()
    }
}

/// `verified` with its client ID qualified by the source, as the JSON list
/// Python writes, and its original client ID the one the source reported.
/// It returns `None` when the issuer is a list or an object, which Python
/// cannot write with `str` as this port does.
fn qualify(source: &Source, mut verified: AccessToken) -> Option<AccessToken> {
    let issuer = match verified.claims.get("iss") {
        None | Some(Value::Null) => Value::Null,
        Some(iss) => Value::String(python::text(iss)?),
    };
    let subject = verified.subject.clone().filter(|s| !s.is_empty());
    let nested = source.provider.is::<MultiAuth>() && verified.original_client_id.is_some();
    if !nested {
        verified.original_client_id = Some(verified.client_id.clone());
    }
    let qualified = Value::Array(vec![
        source.id.clone().into(),
        verified.client_id.clone().into(),
        issuer,
        subject.map_or(Value::Null, Value::String),
    ]);
    verified.client_id = python::json(&qualified);
    Some(verified)
}
