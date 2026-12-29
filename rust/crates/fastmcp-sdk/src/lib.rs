//! A Rust port of [FastMCP](https://github.com/PrefectHQ/fastmcp), the
//! framework for building [Model Context Protocol](https://modelcontextprotocol.io)
//! servers and clients, built on `rmcp`, the official MCP Rust SDK.
//!
//! An MCP server gives a model operations it can call (tools), content it
//! can read by URI (resources), and message templates it can use (prompts).
//! fastmcp builds those from ordinary functions: mark a function with
//! [`#[tool]`](macro@tool), register it on a [`FastMCP`] server, and fastmcp
//! derives the input schema from the parameter types, checks each call's
//! arguments against it, and turns the return value into the result the
//! client receives.
//!
//! ```rust
//! use fastmcp::{FastMCP, client::Client, tool, tools};
//! use serde_json::json;
//!
//! /// Add two numbers.
//! #[tool]
//! fn add(a: i64, b: i64) -> i64 {
//!     a + b
//! }
//!
//! #[tokio::main]
//! async fn main() -> Result<(), Box<dyn std::error::Error>> {
//!     let mcp = FastMCP::new("Calculator").tools(tools![add]);
//!
//!     let client = Client::connect(&mcp).await?;
//!     let sum = client.call_tool("add", json!({ "a": 2, "b": 3 })).await?;
//!     assert_eq!(sum.data::<i64>()?, 5);
//!     client.close().await?;
//!     Ok(())
//! }
//! ```
//!
//! A program serves the same server with [`FastMCP::run`], which reads the
//! `FASTMCP_*` environment variables and serves stdio or Streamable HTTP.
//!
//! # Modules
//!
//! - [`tools`](mod@tools), [`resources`](mod@resources), [`prompts`](mod@prompts), and [`skills`]: the components
//!   a server offers, each with a builder for code that does not use the
//!   attribute macros.
//! - [`Context`]: what a handler receives about its request, for logging,
//!   progress, cancellation, and request-scoped values.  A
//!   [detached](Context::detached) context restores a request for a
//!   background task.
//! - [`ServerHandle`]: the live registry that every clone of a server
//!   shares, for adding components while it serves.
//! - [`extension`]: server extensions, which add capabilities, request
//!   methods, a `tools/call` interceptor, and a lifespan.
//! - [`middleware`]: code that runs around every request the server
//!   answers, to observe, change, refuse, or answer it.
//! - [`store`]: the key-value store a server keeps its own state in, and
//!   an in-memory implementation.
//! - [`elicitation`]: asking the user for input in the middle of a tool
//!   call.
//! - [`apps`]: the identifiers for MCP Apps pages.
//! - [`transport`]: the settings and HTTP service that serve a server.
//! - `auth`: bearer token authorization for HTTP, which the
//!   `fastmcp-sdk-auth` crate's providers plug into.
//! - `client`: a client for any server that speaks MCP 2026-07-28.
//! - [`protocol`]: the `rmcp` protocol types that this API exposes.
//! - `http`: the `http` crate, whose `HeaderMap` [`Context`] returns.
//!
//! # Features
//!
//! | Feature | Default | Adds |
//! | --- | --- | --- |
//! | `macros` | yes | `#[tool]`, `#[resource]`, and `#[prompt]` |
//! | `client` | yes | `client::Client`, in memory and over a subprocess's stdio |
//! | `http-server` | yes | `FastMCP::run`, `FastMCP::run_http`, `FastMCP::serve_http`, `FastMCP::http_service`, `FastMCP::auth`, the `auth` module, `Context::http_headers`, and `Context::all_http_headers` |
//! | `http-client` | no | URL targets for the client, over reqwest with rustls |
//! | `testing` | no | `store::testing`, the checks every key-value store passes |
//! | `rate-limit` | no | `RateLimitingMiddleware` and `SlidingWindowRateLimitingMiddleware` |
//!
//! # Protocol
//!
//! fastmcp speaks only MCP 2026-07-28, the stateless revision of the
//! protocol, as server and as client.  A client that starts with
//! `initialize` gets an "Unsupported protocol version" error, and the
//! client returns an error when a server does not offer 2026-07-28.
//!
//! # Guide
//!
//! The user guide is the `docs/` directory of the repository, starting with
//! `docs/quickstart.md`, and every Rust example in it is compiled as a
//! doctest of this crate.
//!
//! This crate is pre-release, and its API can change in any release before
//! 1.0.0.

// The macros expand to paths that start with `::fastmcp`, and this lets those
// paths resolve inside this crate's own tests, doctests, and examples.
extern crate self as fastmcp;

/// The protocol types from `rmcp`, the official Rust SDK, that this crate's
/// API exposes.  This module follows `rmcp`'s major version.
pub use rmcp::model as protocol;

pub mod apps;
pub mod auth;
#[cfg(feature = "client")]
pub mod client;
pub mod completion;
mod context;
pub mod elicitation;
mod error;
pub mod extension;
pub mod manifest;
pub mod middleware;
pub mod prompts;
pub mod providers;
#[cfg(feature = "proxy")]
pub mod proxy;
#[cfg(feature = "proxy")]
pub use proxy::create_proxy;
pub mod resources;
mod server;
pub mod sessions;
pub mod skills;
pub mod store;
mod subscriptions;
pub mod telemetry;
pub mod tools;
pub mod transforms;
pub mod transport;
pub mod versions;
pub mod visibility;

#[cfg(doctest)]
mod doc_examples;
#[cfg(doctest)]
mod skill_examples;

pub use context::{
    AccessToken, Context, ContextSink, FromContext, LogLevel, Logger, RequestKind, RequestSnapshot,
    TransportKind,
};
pub use error::{Error, ProtocolError};
#[cfg(feature = "macros")]
pub use fastmcp_sdk_macros::{prompt, resource, tool};
pub use server::{Changed, Changes, FastMCP, Running, ServerHandle, State};
/// The token that cancels a [detached](Context::detached) context, from
/// `tokio-util`, so that code making one needs no dependency of its own.
pub use tokio_util::sync::CancellationToken;
pub use tools::Json;

/// The `http` crate, at the version whose types this API uses, such as the
/// `http::HeaderMap` that [`Context::http_headers`] returns.
#[cfg(feature = "http-server")]
pub use http;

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
    /// A panic in the function is raised again on the calling task, so the
    /// tool's panic guard reports it with the masked message, as it does a
    /// panic in any other handler.  Returning the `JoinError` instead would
    /// send the panic's message to the client.
    ///
    /// # Errors
    ///
    /// Never returns an error; the `Result` is the type the macro's
    /// expansion uses for every handler.
    pub async fn spawn_blocking<T: Send + 'static>(
        f: impl FnOnce() -> T + Send + 'static,
    ) -> Result<T, ToolError> {
        tokio::task::spawn_blocking(crate::tools::attempts::counted(f))
            .await
            .map_err(resume_panic)
    }

    fn resume_panic(error: tokio::task::JoinError) -> ToolError {
        std::panic::resume_unwind(error.into_panic())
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
