//! A Rust port of [FastMCP](https://github.com/PrefectHQ/fastmcp), the
//! framework for building [Model Context Protocol](https://modelcontextprotocol.io)
//! servers and clients.
//!
//! This crate is pre-release.  Its public API is being designed and will
//! change without notice until the first tagged release.
//!
//! ```
//! assert_eq!(fastmcp::version(), env!("CARGO_PKG_VERSION"));
//! ```

#[cfg(feature = "macros")]
pub use fastmcp_rs_macros::{prompt, resource, tool};

/// Returns the version of this crate, as written in its `Cargo.toml`.
pub fn version() -> &'static str {
    env!("CARGO_PKG_VERSION")
}

#[cfg(test)]
mod tests {
    use super::version;

    #[test]
    fn version_matches_the_manifest() {
        assert_eq!(version(), "0.1.0");
    }
}
