//! An OAuth 2.1 authorization server for fastmcp-sdk servers: the port of
//! Python `FastMCP`'s `OAuthProvider` and of the MCP SDK's authorization
//! server handlers it serves.
//!
//! An [`AuthorizationServer`] serves the endpoints (authorization server
//! metadata, `/authorize`, `/token`, and optionally `/register` and
//! `/revoke`) over an [`OAuthProvider`], which stores clients, codes, and
//! tokens, and verifies the access tokens it issued on every MCP request.
//! [`InMemoryOAuthProvider`] keeps them in memory, for tests and
//! development.
//!
//! ```
//! use fastmcp::FastMCP;
//! use fastmcp_oauth::{AuthorizationServer, ClientRegistrationOptions, InMemoryOAuthProvider};
//!
//! let server = AuthorizationServer::builder(InMemoryOAuthProvider::new(), "http://localhost:8000")
//!     .client_registration(ClientRegistrationOptions::new())
//!     .revocation(true)
//!     .build()?;
//! let mcp = FastMCP::new("notes").auth(server);
//! # drop(mcp);
//! # Ok::<(), fastmcp_oauth::ConfigError>(())
//! ```

pub mod cimd;
mod client_auth;
#[cfg(doctest)]
mod doc_examples;
mod handlers;
pub mod keys;
mod memory;
pub mod oidc;
mod provider;
mod proxy;
mod random;
pub mod redirect;
mod server;
mod tokens;
mod upstream;

pub use self::{
    memory::InMemoryOAuthProvider,
    oidc::{DiscoveryOptions, OidcConfiguration, OidcProxyBuilder},
    provider::{
        AuthorizationCode, AuthorizationParams, AuthorizeError, AuthorizeErrorCode, ClientInfo,
        DEFAULT_GRANT_TYPES, IdentityAssertionParams, JWT_BEARER_GRANT_TYPE, OAuthError,
        OAuthProvider, ProviderError, RefreshToken, RegistrationError, RegistrationErrorCode,
        RevocableToken, TokenError, TokenErrorCode, TokenResponse, construct_redirect_uri,
    },
    proxy::{
        AuthorizeUrlBuilder, Consent, ConsentPage, HookError, IdentityAssertion, JsonObject,
        OAuthProxy, OAuthProxyBuilder, ProxyAuthorizer, ProxyHooks, ProxyTransaction,
        UpstreamTokenSet,
    },
    server::{
        AuthorizationServer, AuthorizationServerBuilder, ClientRegistrationOptions, ConfigError,
    },
    upstream::UpstreamAuthMethod,
};

// The store a proxy keeps its records in by Python's default, which the
// docs build, linked so the workspace's license, advisory, and platform
// builds cover it.
use fastmcp_store_file as _;
