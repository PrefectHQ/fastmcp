//! The authorization server's endpoints, beyond what Python's golden
//! vectors cover: PKCE and redirect URI binding, client authentication,
//! refresh rotation, body limits, provider failures, configuration, and the
//! server as a `FastMCP` server's auth provider.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod authorize;
mod client_auth;
mod config;
mod edge;
mod failures;
mod fastmcp_server;
mod records;
mod register;
mod revoke;
mod support;
mod token;
