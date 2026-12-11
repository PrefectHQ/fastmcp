//! How a client reached the server.

use serde::{Deserialize, Serialize};

use super::Context;

/// How the client of a request connected to the server.
///
/// Python `FastMCP` reports `"stdio"` and `"streamable-http"`, and nothing
/// for a client in the same process; [`TransportKind::as_str`] gives the
/// same strings, and [`TransportKind::Memory`] covers that case.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
#[non_exhaustive]
pub enum TransportKind {
    /// The process's standard input and output, from
    /// [`FastMCP::run_stdio`](crate::FastMCP::run_stdio).
    Stdio,
    /// Streamable HTTP.
    StreamableHttp,
    /// A [`Client`](crate::client::Client) in the same process, connected
    /// to the server value itself.
    Memory,
}

impl TransportKind {
    /// The name Python `FastMCP` gives the transport: `"stdio"`,
    /// `"streamable-http"`, or, for a client in the same process,
    /// `"memory"`.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Stdio => "stdio",
            Self::StreamableHttp => "streamable-http",
            Self::Memory => "memory",
        }
    }
}

impl Context {
    /// How the client of this request connected, or `None` for a
    /// connection that the server did not make, such as one that a program
    /// serves itself with [`FastMCP::serve_io`](crate::FastMCP::serve_io).
    /// A [detached](Context::detached) context reports the transport of
    /// the request it was snapshotted from.
    ///
    /// The client does not choose this, so it is safe to branch on.
    pub fn transport(&self) -> Option<TransportKind> {
        self.inner.transport
    }
}
