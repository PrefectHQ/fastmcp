//! The middleware that Python `FastMCP` ships in `fastmcp.server.middleware`,
//! with the same behavior, built on the public [`Middleware`](super::Middleware)
//! trait.
//!
//! Each one is a type with a builder, added with
//! [`FastMCP::middleware`](crate::FastMCP::middleware).  The first added
//! runs outermost, so add [`UsageMiddleware`] and the logging and timing
//! middleware first, and [`ErrorHandlingMiddleware`] after them.
//!
//! Every built-in that writes an error's text where an operator or a client
//! can read it follows the server's
//! [`mask_error_details`](crate::FastMCP::mask_error_details): when the
//! server masks, it writes only text that the client is shown anyway, and
//! says that the details are hidden for any other error.  Middleware sees
//! an error before the server masks it, and an error that a middleware
//! builds is not masked afterward, so each has to apply the rule itself.

mod dereference;
mod error_handling;
mod logging;
#[cfg(feature = "rate-limit")]
mod rate_limit;
mod response_cache;
mod response_limit;
mod retry;
#[cfg(test)]
mod tests;
mod timing;
mod tool_injection;
mod tool_timeout;
mod usage;

use std::{fmt::Write as _, time::Duration};

use tracing::Level;

#[cfg(feature = "rate-limit")]
pub use self::rate_limit::{RateLimitingMiddleware, SlidingWindowRateLimitingMiddleware};
pub use self::{
    dereference::DereferenceRefsMiddleware,
    error_handling::{ErrorClass, ErrorHandlingMiddleware},
    logging::{LoggingMiddleware, StructuredLoggingMiddleware},
    response_cache::{CacheMethod, CacheStatistics, ResponseCachingMiddleware},
    response_limit::ResponseLimitingMiddleware,
    retry::{RetryMiddleware, is_transient},
    timing::{DetailedTimingMiddleware, TimingMiddleware},
    tool_injection::{Access, InjectedTool, ToolInjectionMiddleware},
    tool_timeout::ToolTimeoutMiddleware,
    usage::{Usage, UsageMiddleware, UsageRecorder, UserId},
};
pub(crate) use self::{
    response_cache::{prevent_caching, track_response},
    tool_injection::InjectedCall,
    tool_timeout::{timed_out_message, within},
};
use crate::{Context, middleware::RequestError};

/// Writes `text` as a `tracing` event at `level`.
fn emit(level: Level, text: &str) {
    const TARGET: &str = "fastmcp::middleware";
    match level {
        Level::ERROR => tracing::error!(target: TARGET, "{text}"),
        Level::WARN => tracing::warn!(target: TARGET, "{text}"),
        Level::INFO => tracing::info!(target: TARGET, "{text}"),
        Level::DEBUG => tracing::debug!(target: TARGET, "{text}"),
        Level::TRACE => tracing::trace!(target: TARGET, "{text}"),
    }
}

/// Whether the client is shown the text of `error` even when the server
/// masks error details: a message, which the client is always shown, and a
/// JSON-RPC error.  An unexpected error's text is the part masking hides.
fn client_sees(error: &RequestError) -> bool {
    error.cause().is_none()
}

/// The text of `error` that a middleware may write where a client can
/// read it, or `None` when masking hides all of it.  `details` is the
/// middleware's own opt-in to the full text.
fn visible_text(ctx: Option<&Context>, error: &RequestError, details: bool) -> Option<String> {
    // A notification has no request, so no client to compare against; the
    // text stays hidden unless the middleware was told to show it.
    let masks = ctx.is_none_or(Context::mask_error_details);
    (details || !masks || client_sees(error)).then(|| error.to_string())
}

/// [`visible_text`], with a placeholder for hidden text.
fn loggable(ctx: Option<&Context>, error: &RequestError, details: bool) -> String {
    visible_text(ctx, error, details).unwrap_or_else(|| "(details hidden)".to_owned())
}

/// A duration in seconds the way Python writes a float: `5.0`, `0.02`.
fn seconds(duration: Duration) -> String {
    let mut text = String::new();
    // Writing to a String does not fail.
    let _ = write!(text, "{:?}", duration.as_secs_f64());
    text
}

/// An error and everything it wraps, outermost first: what a handler
/// returned with `?`, then each of its sources.  A message or a JSON-RPC
/// error has none.
fn causes(error: &RequestError) -> impl Iterator<Item = &(dyn std::error::Error + 'static)> {
    let first = error
        .cause()
        .map(|cause| cause as &(dyn std::error::Error + 'static));
    std::iter::successors(first, |cause| cause.source())
}
