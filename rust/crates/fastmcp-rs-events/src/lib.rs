//! The events extension for fastmcp-rs servers, the port of Python
//! `FastMCP`'s `EventsExtension` and `EventLog`.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use fastmcp as _;
use hmac as _;
#[cfg(feature = "redis")]
use redis as _;
use reqwest as _;
use sha2 as _;
