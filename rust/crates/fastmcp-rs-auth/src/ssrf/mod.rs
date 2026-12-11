//! Fetching URLs that a client or a token names, such as a JWKS URI, a
//! client ID metadata document, or a webhook target, without reaching
//! addresses inside the server's own network.  It ports the `ssrf` module
//! of Python `FastMCP`'s auth package and refuses what it refuses.
//!
//! A [`Fetcher`] accepts only `https` URLs.  It resolves the host and
//! refuses the fetch if any address it gets back fails [`is_allowed`].  It
//! then hands the HTTP client a resolver that answers with exactly those
//! addresses, checking each again, so the connection goes only to an
//! address that was checked: a second DNS answer, as in DNS rebinding,
//! cannot move it to a private address.  It follows no redirects, uses no
//! proxy, caps the response size, and bounds each connect and read and the
//! whole fetch with timeouts.
//!
//! Where a trusted outbound proxy is the only way out of the network,
//! setting `FASTMCP_SSRF_TRUST_PROXY` to `true` skips the DNS and address
//! checks and sends every fetch through the proxy that `HTTPS_PROXY` or
//! `ALL_PROXY` names, which must be an `http` or `https` URL.  `NO_PROXY`
//! is ignored in that mode, and a fetch with no proxy configured is
//! refused, because sending it direct would leave it with no protection at
//! all.  The protection then depends on what the proxy refuses.
//!
//! A [`ConnectGate`] given to [`Fetcher::connect_gate`] sees the checked
//! addresses of each fetch before it connects, and can refuse the fetch,
//! for instance to cap how many fetches reach one address at once.
//!
//! Every error is an [`Error::Unsafe`] when the URL or its addresses were
//! refused, or an [`Error::Fetch`] when an allowed fetch failed, each with
//! the message Python `FastMCP` uses for the same failure, or an
//! [`Error::Limited`] when a connect gate refused the fetch.

mod allow;
mod fetch;

pub use allow::is_allowed;
pub use fetch::{ConnectGate, Fetcher, Response};

/// Why a fetch did not return a response.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[non_exhaustive]
pub enum Error {
    /// The URL, or an address its host resolves to, was refused: it is not
    /// `https`, has no host or an invalid port, or resolves to an address
    /// that [`is_allowed`] refuses.  Python raises `SSRFError` here.
    #[error("{0}")]
    Unsafe(String),
    /// The fetch was allowed but failed: a status that was not accepted, a
    /// body over the size cap, a timeout, or a connection error.  Python
    /// raises `SSRFFetchError` here.
    #[error("{0}")]
    Fetch(String),
    /// The fetcher's [`ConnectGate`] refused the fetch before it
    /// connected, with the gate's message.  Python has no such gate.
    #[error("{0}")]
    Limited(String),
}
