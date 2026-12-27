//! Token verification for fastmcp-sdk servers, the port of Python `FastMCP`'s
//! `fastmcp.server.auth` verifiers: [`JwtVerifier`],
//! [`IntrospectionTokenVerifier`], [`RemoteAuthProvider`], [`MultiAuth`],
//! and [`StaticTokenVerifier`] and [`DebugTokenVerifier`] for tests, with
//! the [`ssrf`] fetcher that reads URLs from untrusted input.
//!
//! Give a provider to [`FastMCP::auth`](fastmcp::FastMCP::auth), and the
//! HTTP transport requires a bearer token on every request:
//!
//! ```no_run
//! use fastmcp::FastMCP;
//! use fastmcp_auth::{JwtVerifier, RemoteAuthProvider};
//!
//! #[tokio::main]
//! async fn main() -> Result<(), Box<dyn std::error::Error>> {
//!     let verifier = JwtVerifier::builder()
//!         .jwks_uri("https://auth.example.com/.well-known/jwks.json")
//!         .issuer("https://auth.example.com")
//!         .audience("https://api.example.com/mcp")
//!         .build()?;
//!     let auth = RemoteAuthProvider::builder(verifier)
//!         .authorization_server("https://auth.example.com")
//!         .base_url("https://api.example.com")
//!         .build()?;
//!     FastMCP::new("Notes").auth(auth).run().await?;
//!     Ok(())
//! }
//! ```
//!
//! The verifiers follow Python's rules, not the defaults of the libraries
//! underneath: the tests replay tokens, introspection responses, and HTTP
//! requests that Python `FastMCP` judged, and expect the same verdicts.
//!
//! # Features
//!
//! | Feature | Adds |
//! | --- | --- |
//! | `testing` | `testing::RsaKeyPair` and `testing::FakeIdp`, for tests and local development |

mod debug;
mod introspection;
mod jwks;
mod jws;
mod jwt;
mod keys;
mod metadata;
mod multi;
mod python;
mod remote;
pub mod ssrf;
mod static_tokens;
#[cfg(feature = "testing")]
pub mod testing;
mod token_cache;
mod url;

#[cfg(doctest)]
mod doc_examples;

pub use self::{
    debug::DebugTokenVerifier,
    introspection::{
        ClientAuthMethod, IntrospectionTokenVerifier, IntrospectionTokenVerifierBuilder,
    },
    jwt::{JwtVerifier, JwtVerifierBuilder},
    keys::{Algorithm, UnsupportedAlgorithm},
    metadata::ProtectedResourceMetadata,
    multi::{MultiAuth, MultiAuthBuilder, source_id},
    remote::{RemoteAuthProvider, RemoteAuthProviderBuilder},
    static_tokens::{StaticToken, StaticTokenVerifier},
    token_cache::TokenCache,
    url::resource_url,
};

/// A provider's configuration that cannot work, such as a verifier with
/// neither a key nor a key set URL.  It is Python's `ValueError` from a
/// provider's constructor.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("{0}")]
pub struct ConfigError(String);

impl ConfigError {
    pub(crate) fn new(message: impl Into<String>) -> Self {
        Self(message.into())
    }
}

impl From<reqwest::Error> for ConfigError {
    fn from(error: reqwest::Error) -> Self {
        Self(format!("the HTTP client cannot be built: {error}"))
    }
}

/// The client a provider fetches with when the application gives none: it
/// follows no redirects, so a configured URL cannot send the request
/// elsewhere, and gives up after `timeout`.
pub(crate) fn http_client(timeout: std::time::Duration) -> Result<reqwest::Client, ConfigError> {
    let builder = reqwest::Client::builder().timeout(timeout);
    Ok(builder
        .redirect(reqwest::redirect::Policy::none())
        .build()?)
}

/// The text of an error, as a function so that every call site shares
/// one copy of it.
#[expect(
    clippy::needless_pass_by_value,
    reason = "map_err passes the error by value"
)]
pub(crate) fn error_text(error: impl ToString) -> String {
    error.to_string()
}

#[cfg(test)]
mod tests {
    use crate::ConfigError;

    #[test]
    fn a_client_error_says_the_client_cannot_be_built() {
        let error = reqwest::Client::new().get("not a url").build().unwrap_err();
        let message = ConfigError::from(error).to_string();
        assert!(
            message.starts_with("the HTTP client cannot be built: "),
            "{message}"
        );
    }
}
