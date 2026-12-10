//! Checks that `jsonwebtoken` builds with both of its crypto backends, `aws_lc_rs`
//! and `rust_crypto`, turned on at once, as they are when an application
//! enables `rust_crypto` beside fastmcp-rs-auth.  It is never published.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use jsonwebtoken as _;
