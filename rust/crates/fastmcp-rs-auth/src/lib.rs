//! Token verification for fastmcp-rs servers, the port of Python `FastMCP`'s
//! `fastmcp.server.auth` verifiers: `JwtVerifier`, token introspection, static
//! and debug verifiers, `MultiAuth`, and `RemoteAuthProvider`.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use fastmcp as _;
use jsonwebtoken as _;
use reqwest as _;
