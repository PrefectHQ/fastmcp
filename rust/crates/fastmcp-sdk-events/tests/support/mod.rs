//! The Redis server the tests use.
//!
//! `FASTMCP_TEST_REDIS_URL` names it.  `just test`, `just cov`, and `just
//! interop` start one with docker when the variable is unset, and the Linux
//! CI jobs run one as a service container.  Without one, each test returns
//! at once and says why, except in CI on Linux, where skipping would hide
//! the tests, so there the test fails.

const URL_VARIABLE: &str = "FASTMCP_TEST_REDIS_URL";

/// The URL of the test Redis server, or `None` when the tests skip.
#[expect(clippy::print_stderr, reason = "a skipped test says why")]
pub(crate) fn redis_url() -> Option<String> {
    let url = std::env::var(URL_VARIABLE).ok();
    let required = std::env::var_os("CI").is_some() && cfg!(target_os = "linux");
    assert!(
        url.is_some() || !required,
        "CI on Linux needs {URL_VARIABLE} to run the Redis event log tests"
    );
    if url.is_none() {
        eprintln!(
            "skipping: set {URL_VARIABLE}, or run `just test` with docker installed, to run the Redis event log tests"
        );
    }
    url
}

/// A key prefix that no other test or run uses.
pub(crate) fn unique() -> String {
    format!("redislogtest_{:016x}", rand::random::<u64>())
}
