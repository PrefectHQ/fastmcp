//! An OAuth 2.1 authorization server for fastmcp-rs servers: the port of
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
mod provider;
mod random;
pub mod redirect;
mod server;

pub use self::{
    memory::InMemoryOAuthProvider,
    provider::{
        AuthorizationCode, AuthorizationParams, AuthorizeError, AuthorizeErrorCode, ClientInfo,
        DEFAULT_GRANT_TYPES, IdentityAssertionParams, JWT_BEARER_GRANT_TYPE, OAuthError,
        OAuthProvider, ProviderError, RefreshToken, RegistrationError, RegistrationErrorCode,
        RevocableToken, TokenError, TokenErrorCode, TokenResponse, construct_redirect_uri,
    },
    server::{
        AuthorizationServer, AuthorizationServerBuilder, ClientRegistrationOptions, ConfigError,
    },
};

// The crates the proxy and the named providers will use, linked already so
// the workspace's license, advisory, and platform builds cover them.
use fastmcp_store_file as _;
use oauth2 as _;
