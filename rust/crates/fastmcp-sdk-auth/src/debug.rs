//! [`DebugTokenVerifier`], the port of Python `FastMCP`'s
//! `DebugTokenVerifier`.

use std::{fmt, future::Future, pin::Pin, sync::Arc};

use fastmcp::{
    AccessToken,
    auth::{AuthProvider, VerifyError},
};

type Validate = Arc<dyn Fn(String) -> Pin<Box<dyn Future<Output = bool> + Send>> + Send + Sync>;

/// Accepts any token that a validation function accepts, for tests,
/// development, and opaque tokens with no introspection endpoint.  It is
/// Python `FastMCP`'s `DebugTokenVerifier`.  It checks nothing else, so use
/// it only where you understand what it lets in.
///
/// ```
/// use fastmcp_auth::DebugTokenVerifier;
///
/// let verifier = DebugTokenVerifier::new()
///     .validate(|token| async move { token.starts_with("dev-") })
///     .client_id("dev-client")
///     .scopes(["notes:read"]);
/// ```
#[derive(Clone)]
pub struct DebugTokenVerifier {
    validate: Option<Validate>,
    client_id: String,
    scopes: Vec<String>,
    required_scopes: Vec<String>,
}

impl fmt::Debug for DebugTokenVerifier {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("DebugTokenVerifier")
            .field("client_id", &self.client_id)
            .field("scopes", &self.scopes)
            .field("required_scopes", &self.required_scopes)
            .finish_non_exhaustive()
    }
}

impl Default for DebugTokenVerifier {
    fn default() -> Self {
        Self::new()
    }
}

impl DebugTokenVerifier {
    /// A verifier that accepts every token that is not blank, as client
    /// `debug-client` with no scopes.
    pub fn new() -> Self {
        Self {
            validate: None,
            client_id: "debug-client".to_owned(),
            scopes: Vec::new(),
            required_scopes: Vec::new(),
        }
    }

    /// Accepts only the tokens for which `validate` returns true.
    #[must_use]
    pub fn validate<F, Fut>(mut self, validate: F) -> Self
    where
        F: Fn(String) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = bool> + Send + 'static,
    {
        self.validate = Some(Arc::new(move |token| Box::pin(validate(token))));
        self
    }

    /// The client ID of every token.
    #[must_use]
    pub fn client_id(mut self, client_id: impl Into<String>) -> Self {
        self.client_id = client_id.into();
        self
    }

    /// The scopes every token grants.
    #[must_use]
    pub fn scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.scopes = scopes.into_iter().map(Into::into).collect();
        self
    }

    /// The scopes every request needs, which the HTTP transport checks
    /// against the granted [`scopes`](Self::scopes).
    #[must_use]
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = scopes.into_iter().map(Into::into).collect();
        self
    }
}

impl AuthProvider for DebugTokenVerifier {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        if token.trim().is_empty() {
            return Err(VerifyError::invalid("the token is empty"));
        }
        if let Some(validate) = &self.validate
            && !validate(token.to_owned()).await
        {
            return Err(VerifyError::invalid("the token did not validate"));
        }
        let mut verified = AccessToken::new(token, self.client_id.clone(), self.scopes.clone());
        verified.claims.insert("token".into(), token.into());
        Ok(verified)
    }

    fn required_scopes(&self) -> Vec<String> {
        self.required_scopes.clone()
    }
}
