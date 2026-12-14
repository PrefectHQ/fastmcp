//! The events methods over the HTTP service, as a 2026-07-28 client
//! calls them.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod poll;
mod stream;
mod support;
