//! Replays what Python `FastMCP` 4.2.8 decided, written by
//! `interop/jwt_vectors.py` into `tests/golden`, and expects this port to
//! decide the same.  The Go port replays the same files.

#![expect(
    clippy::unwrap_used,
    clippy::panic,
    reason = "test helpers fail the test the same way the tests do"
)]

mod bearer;
mod introspection;
mod jwt;
mod support;
