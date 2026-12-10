//! A wrapper that encrypts each value of a fastmcp-rs key-value store with
//! Fernet, in the envelope that Python `FastMCP`'s encryption wrapper writes.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use fastmcp as _;
use fernet as _;
