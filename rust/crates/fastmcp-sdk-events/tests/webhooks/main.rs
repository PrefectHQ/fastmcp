//! Webhook delivery over the HTTP service, to a local TLS receiver.

#![expect(
    clippy::unwrap_used,
    clippy::expect_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod deliver;
mod receiver;
mod subscribe;
mod support;
mod verified;
