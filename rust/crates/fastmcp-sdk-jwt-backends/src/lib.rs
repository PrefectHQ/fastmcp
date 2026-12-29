//! Checks that `jsonwebtoken` builds with both of its crypto backends, `aws_lc_rs`
//! and `rust_crypto`, turned on at once, as they are when an application
//! enables `rust_crypto` beside fastmcp-sdk-auth.  It is never published.
//!
//! With both on, `jsonwebtoken` has no default provider and panics on the
//! first verification unless one is installed, so the tests verify tokens
//! through fastmcp-sdk-auth, which installs `aws_lc_rs`.

// Only the tests use it, and this keeps the unused-dependency lint quiet.
use jsonwebtoken as _;
