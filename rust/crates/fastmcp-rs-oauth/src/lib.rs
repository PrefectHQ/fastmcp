//! An OAuth authorization server for fastmcp-rs servers, the port of Python
//! `FastMCP`'s `OAuthProvider`, `OAuthProxy`, and `OIDCProxy`.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use fastmcp as _;
use fastmcp_auth as _;
use fastmcp_store_encrypted as _;
use fastmcp_store_file as _;
use hkdf as _;
use oauth2 as _;
use pbkdf2 as _;
