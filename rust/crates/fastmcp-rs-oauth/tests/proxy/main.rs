//! The OAuth proxy in front of a fake upstream provider: the flow from
//! registration to verified tokens, refresh and revocation, the callback,
//! its security defaults, hooks, and failures.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod callback;
mod consent;
mod failures;
mod flow;
mod hooks;
mod identity;
mod lifetimes;
mod oidc;
mod options;
mod panics;
mod refresh;
mod revoke;
mod security;
mod support;
mod upstream;
