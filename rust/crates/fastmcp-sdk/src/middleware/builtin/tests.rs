//! Tests of the built-in middleware through the in-memory client.  They are
//! unit tests, not integration tests, because every request runs through the
//! chain, and coverage counts a function's unit tests on their own.

mod debug;
mod dereference;
mod error_handling;
mod logging;
#[cfg(feature = "rate-limit")]
mod rate_limit;
mod response_limit;
mod retry;
mod support;
mod timing;
mod tool_injection;
mod tool_timeout;
mod usage;
