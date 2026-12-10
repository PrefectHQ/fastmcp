//! [`StaticTokenVerifier`], the port of Python `FastMCP`'s
//! `StaticTokenVerifier`.

use std::collections::HashMap;

use fastmcp::{
    AccessToken,
    auth::{AuthProvider, VerifyError},
    protocol::JsonObject,
};

use crate::jwt::now;

/// What a [`StaticTokenVerifier`] returns for one token.
#[derive(Clone, Debug, Default, PartialEq)]
#[non_exhaustive]
pub struct StaticToken {
    /// The client the token belongs to.
    pub client_id: String,
    /// The scopes the token grants.
    pub scopes: Vec<String>,
    /// When the token stops verifying, in seconds since the Unix epoch.
    pub expires_at: Option<i64>,
    /// The user the token acts for.
    pub subject: Option<String>,
    /// The verified token's claims.
    pub claims: JsonObject,
}

impl StaticToken {
    /// A token of `client_id` that grants `scopes`.
    pub fn new<S: Into<String>>(
        client_id: impl Into<String>,
        scopes: impl IntoIterator<Item = S>,
    ) -> Self {
        Self {
            client_id: client_id.into(),
            scopes: scopes.into_iter().map(Into::into).collect(),
            ..Self::default()
        }
    }

    /// The token stops verifying at `expires_at`, in seconds since the Unix
    /// epoch.
    #[must_use]
    pub fn expires_at(mut self, expires_at: i64) -> Self {
        self.expires_at = Some(expires_at);
        self
    }

    /// The user the token acts for.
    #[must_use]
    pub fn subject(mut self, subject: impl Into<String>) -> Self {
        self.subject = Some(subject.into());
        self
    }
}

/// Verifies tokens against a fixed table, for development and tests: a
/// token verifies when the table holds it, it has not expired, and it
/// grants every required scope.  It is Python `FastMCP`'s
/// `StaticTokenVerifier`.  Never use it in production, where the tokens
/// would sit in the program as plain text.
///
/// ```
/// use fastmcp_auth::{StaticToken, StaticTokenVerifier};
///
/// let verifier = StaticTokenVerifier::new([
///     ("dev-token", StaticToken::new("dev-client", ["notes:read"])),
/// ])
/// .required_scopes(["notes:read"]);
/// ```
#[derive(Clone, Default)]
pub struct StaticTokenVerifier {
    tokens: HashMap<String, StaticToken>,
    required_scopes: Vec<String>,
}

// Written by hand so that the tokens never reach a log.
impl std::fmt::Debug for StaticTokenVerifier {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("StaticTokenVerifier")
            .field("tokens", &self.tokens.len())
            .field("required_scopes", &self.required_scopes)
            .finish()
    }
}

impl StaticTokenVerifier {
    /// A verifier for the tokens in `tokens`.
    pub fn new<T: Into<String>>(tokens: impl IntoIterator<Item = (T, StaticToken)>) -> Self {
        let tokens = tokens.into_iter().map(|(token, data)| (token.into(), data));
        Self {
            tokens: tokens.collect(),
            required_scopes: Vec::new(),
        }
    }

    /// The scopes every token must grant.
    #[must_use]
    pub fn required_scopes<S: Into<String>>(mut self, scopes: impl IntoIterator<Item = S>) -> Self {
        self.required_scopes = scopes.into_iter().map(Into::into).collect();
        self
    }
}

impl StaticTokenVerifier {
    fn verify(&self, token: &str) -> Result<AccessToken, VerifyError> {
        let data = self.tokens.get(token);
        let data = data.ok_or_else(|| VerifyError::invalid("the token is not known"))?;
        #[expect(
            clippy::cast_precision_loss,
            reason = "a time in seconds fits in an f64"
        )]
        if data.expires_at.is_some_and(|at| (at as f64) < now()) {
            return Err(VerifyError::invalid("the token has expired"));
        }
        if let Some(missing) = self
            .required_scopes
            .iter()
            .find(|s| !data.scopes.contains(s))
        {
            return Err(VerifyError::invalid(format!(
                "the token lacks the required scope {missing:?}"
            )));
        }
        let mut verified = AccessToken::new(token, data.client_id.clone(), data.scopes.clone());
        verified.expires_at = data.expires_at;
        verified.subject.clone_from(&data.subject);
        verified.claims.clone_from(&data.claims);
        Ok(verified)
    }
}

impl AuthProvider for StaticTokenVerifier {
    fn verify_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send {
        std::future::ready(self.verify(token))
    }

    fn required_scopes(&self) -> Vec<String> {
        self.required_scopes.clone()
    }
}
