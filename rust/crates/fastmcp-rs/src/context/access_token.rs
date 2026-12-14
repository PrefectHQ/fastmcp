//! The access token a request was authenticated with.

use serde::{Deserialize, Serialize};

use crate::{Context, protocol::JsonObject};

/// A verified access token: the bearer token a request carried and what
/// the server learned when it verified it.  The fields are those of Python
/// `FastMCP`'s `AccessToken`.
#[derive(Clone, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct AccessToken {
    /// The token as the client sent it.
    pub token: String,
    /// The client the token was issued to.
    pub client_id: String,
    /// The scopes the token grants.
    pub scopes: Vec<String>,
    /// When the token expires, in seconds since the Unix epoch.
    pub expires_at: Option<i64>,
    /// The resource the token was issued for (RFC 8707).
    pub resource: Option<String>,
    /// The resource owner, the token's `sub`, which is unique only per
    /// issuer.
    #[serde(default)]
    pub subject: Option<String>,
    /// Every claim of the token, for a JWT, or of its introspection.
    pub claims: JsonObject,
    /// The client ID before a provider that composes others, such as
    /// `fastmcp_auth::MultiAuth`, qualified it with the source that verified
    /// the token.
    #[serde(default)]
    pub original_client_id: Option<String>,
}

// Written by hand so that the token never reaches a log, not even as a
// claim that a verifier copied it into.
impl std::fmt::Debug for AccessToken {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("AccessToken")
            .field("token", &super::redact::REDACTED)
            .field("client_id", &self.client_id)
            .field("scopes", &self.scopes)
            .field("expires_at", &self.expires_at)
            .field("resource", &self.resource)
            .field("subject", &self.subject)
            .field("claims", &self.redacted_claims())
            .field("original_client_id", &self.original_client_id)
            .finish()
    }
}

impl AccessToken {
    /// A copy of the claims with credential fields and strings containing
    /// the bearer token redacted, including inside nested objects and arrays.
    /// Use this for a stored identity that does not need the credential.
    #[must_use]
    pub fn redacted_claims(&self) -> serde_json::Value {
        super::redact::claims(&self.claims, &self.token)
    }

    /// A token for `client_id` that grants `scopes`, with no expiry,
    /// resource, subject, or claims.
    pub fn new(
        token: impl Into<String>,
        client_id: impl Into<String>,
        scopes: impl IntoIterator<Item = String>,
    ) -> Self {
        Self {
            token: token.into(),
            client_id: client_id.into(),
            scopes: scopes.into_iter().collect(),
            expires_at: None,
            resource: None,
            subject: None,
            claims: JsonObject::new(),
            original_client_id: None,
        }
    }
}

impl Context {
    /// The access token the request was authenticated with, or `None` when
    /// the server does not authenticate requests or the request came over
    /// stdio or in memory.
    ///
    /// An HTTP server's authentication layer puts the verified token into
    /// the request's extensions, where this reads it.  A detached context
    /// reads it from its snapshot.
    pub fn access_token(&self) -> Option<AccessToken> {
        match &self.inner.source {
            super::Source::Live(request) => live_token(&request.extensions),
            super::Source::Detached { snapshot, .. } => snapshot.access_token.clone(),
        }
    }
}

#[cfg(feature = "http-server")]
pub(crate) fn live_token(extensions: &rmcp::model::Extensions) -> Option<AccessToken> {
    let parts = extensions.get::<http::request::Parts>()?;
    parts.extensions.get::<AccessToken>().cloned()
}

#[cfg(not(feature = "http-server"))]
pub(crate) fn live_token(_: &rmcp::model::Extensions) -> Option<AccessToken> {
    None
}
