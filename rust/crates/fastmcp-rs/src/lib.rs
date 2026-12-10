//! A Rust port of [FastMCP](https://github.com/PrefectHQ/fastmcp), the
//! framework for building [Model Context Protocol](https://modelcontextprotocol.io)
//! servers and clients.
//!
//! This crate is pre-release.  Its public API is being designed and will
//! change without notice until the first tagged release.
//!
//! fastmcp speaks only MCP 2026-07-28, the stateless revision of the
//! protocol, as server and as client.

// The macros expand to paths that start with `::fastmcp`, and this lets those
// paths resolve inside this crate's own tests, doctests, and examples.
extern crate self as fastmcp;

/// The protocol types from `rmcp`, the official Rust SDK, that this crate's
/// API exposes.  This module follows `rmcp`'s major version.
pub use rmcp::model as protocol;

pub mod apps;
#[cfg(feature = "client")]
pub mod client;
mod context;
pub mod elicitation;
mod error;
pub mod prompts;
pub mod resources;
mod server;
pub mod skills;
pub mod tools;
pub mod transport;

#[cfg(doctest)]
mod doc_examples;
#[cfg(doctest)]
mod skill_examples;

pub use context::Context;
pub use error::{Error, ProtocolError};
#[cfg(feature = "macros")]
pub use fastmcp_rs_macros::{prompt, resource, tool};
pub use server::{FastMCP, State};
pub use tools::Json;

/// A parameter type that fastmcp fills in when it calls a tool, resource,
/// or prompt, instead of reading it from the request's arguments.
///
/// The attribute macros treat a parameter whose type is named `Context` or
/// `State` as injected, and assert that the type implements this trait.
#[diagnostic::on_unimplemented(
    message = "parameters named Context or State are injected by fastmcp; mark this one #[arg] to make it a tool argument"
)]
pub trait Injected {}

impl Injected for Context {}
impl Injected for &Context {}
impl<T> Injected for State<T> {}

/// Returns the version of this crate, as written in its `Cargo.toml`.
pub fn version() -> &'static str {
    env!("CARGO_PKG_VERSION")
}

/// Items that the attribute macros' expansions use.  Not part of the API.
#[doc(hidden)]
pub mod __private {
    pub use {schemars, serde, serde_json};

    // Written as `::fastmcp` rather than `crate`, which is the path the
    // macros' expansions use, so the crate's own build resolves it too.
    use ::fastmcp::{Context, State, tools::ToolError};

    /// Reads a `State<T>` parameter's value from the server.
    ///
    /// # Errors
    ///
    /// Returns a tool error when the server has no `T`, which `FastMCP`
    /// rules out before it serves any request.
    pub fn state<T: Clone + Send + Sync + 'static>(ctx: &Context) -> Result<State<T>, ToolError> {
        ctx.state::<T>()
            .map(State)
            .ok_or_else(|| ToolError::new(missing_state::<T>()))
    }

    fn missing_state<T>() -> String {
        format!("no State<{}> was registered", std::any::type_name::<T>())
    }

    /// Runs a `#[tool(blocking)]` function on tokio's blocking thread pool.
    ///
    /// # Errors
    ///
    /// Returns an unexpected tool error when the function panics.
    pub async fn spawn_blocking<T: Send + 'static>(
        f: impl FnOnce() -> T + Send + 'static,
    ) -> Result<T, ToolError> {
        Ok(tokio::task::spawn_blocking(f).await?)
    }

    #[cfg(test)]
    mod tests {
        use super::missing_state;

        #[test]
        fn missing_state_names_the_type() {
            assert_eq!(missing_state::<u8>(), "no State<u8> was registered");
        }
    }
}

#[cfg(test)]
mod tests {
    use super::version;

    #[test]
    fn version_matches_the_manifest() {
        assert_eq!(version(), "0.1.0");
    }
}
