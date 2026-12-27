//! [`RetryMiddleware`].

use std::{io, sync::Arc, time::Duration};

use tracing::Level;

use super::{causes, emit, loggable};
use crate::middleware::{Message, MessageNext, Middleware, Reply, RequestError};

type Predicate = Arc<dyn Fn(&RequestError) -> bool + Send + Sync>;

/// Runs a failed request again, with exponential backoff, when its error is
/// one worth retrying: a dropped or refused connection or a timeout, by
/// default ([`is_transient`]).  It is Python `FastMCP`'s `RetryMiddleware`.
///
/// A request whose client cancelled it is not retried, and the wait between
/// attempts ends with the cancellation.  The delay before retry `n` (from
/// zero) is `base_delay * multiplier^n`, at most `max_delay`.
///
/// A retried tool call runs the tool again, which is wrong for a tool that
/// charges a card or sends a message when the connection fails after the
/// other side acted.  So, unlike Python, by default a `tools/call` is
/// retried only when the tool is annotated `idempotent` or `read_only`
/// (`#[tool(idempotent)]`, [`Tool::idempotent`](crate::tools::Tool::idempotent)).
/// Other methods are retried as in Python.  [`retry_if`](Self::retry_if)
/// replaces this default along with [`is_transient`], and decides for every
/// method.
///
/// Whatever decides, a request is not retried while blocking work from an
/// earlier attempt of the same call is still running, since the next
/// attempt would run the tool twice at once.  See
/// [`Tool::timeout`](crate::tools::Tool::timeout).
///
/// The error a tool timeout returns ([`Tool::timeout`] and
/// [`ToolTimeoutMiddleware`]) is a message, not a timeout error, so the
/// default does not retry it: running the tool again after it ran that
/// long is the caller's decision.
///
/// [`Tool::timeout`]: crate::tools::Tool::timeout
/// [`ToolTimeoutMiddleware`]: super::ToolTimeoutMiddleware
#[derive(Clone)]
pub struct RetryMiddleware {
    max_retries: u32,
    base_delay: Duration,
    max_delay: Duration,
    multiplier: f64,
    retry: Option<Predicate>,
    error_details: bool,
}

impl std::fmt::Debug for RetryMiddleware {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RetryMiddleware")
            .field("max_retries", &self.max_retries)
            .field("base_delay", &self.base_delay)
            .field("max_delay", &self.max_delay)
            .field("multiplier", &self.multiplier)
            .finish_non_exhaustive()
    }
}

impl Default for RetryMiddleware {
    fn default() -> Self {
        Self::new()
    }
}

impl RetryMiddleware {
    /// Three retries, after one, two, and four seconds, on [`is_transient`]
    /// errors.
    pub fn new() -> Self {
        Self {
            max_retries: 3,
            base_delay: Duration::from_secs(1),
            max_delay: Duration::from_mins(1),
            multiplier: 2.0,
            retry: None,
            error_details: false,
        }
    }

    /// How many times to retry, so a request runs at most `max_retries + 1`
    /// times.
    #[must_use]
    pub fn max_retries(mut self, max_retries: u32) -> Self {
        self.max_retries = max_retries;
        self
    }

    /// The wait before the first retry.
    #[must_use]
    pub fn base_delay(mut self, delay: Duration) -> Self {
        self.base_delay = delay;
        self
    }

    /// The longest wait before any retry.
    #[must_use]
    pub fn max_delay(mut self, delay: Duration) -> Self {
        self.max_delay = delay;
        self
    }

    /// What each wait is multiplied by for the next retry.
    ///
    /// # Panics
    ///
    /// Panics when `multiplier` is not finite or is negative.
    #[must_use]
    pub fn backoff_multiplier(mut self, multiplier: f64) -> Self {
        assert!(
            multiplier.is_finite() && multiplier >= 0.0,
            "the backoff multiplier must be finite and not negative"
        );
        self.multiplier = multiplier;
        self
    }

    /// Decides whether an error is worth another attempt, in place of
    /// [`is_transient`] and of the default that retries a tool call only for
    /// an idempotent or read-only tool.  It sees the error as the rest of
    /// the chain returned it, with [`cause`](RequestError::cause) reaching
    /// what a handler returned.
    ///
    /// A predicate that accepts the tool timeout's message retries a call
    /// whose tool timed out.  The retry waits until blocking work from the
    /// earlier attempt has finished, so it never overlaps it.
    #[must_use]
    pub fn retry_if(
        mut self,
        retry: impl Fn(&RequestError) -> bool + Send + Sync + 'static,
    ) -> Self {
        self.retry = Some(Arc::new(retry));
        self
    }

    /// Writes the full text of the error in each warning even when the
    /// server masks error details.
    #[must_use]
    pub fn error_details(mut self, details: bool) -> Self {
        self.error_details = details;
        self
    }

    /// The wait after the given attempt, counting from zero.
    pub(super) fn delay(&self, attempt: u32) -> Duration {
        let max = self.max_delay.as_secs_f64();
        let secs = self.base_delay.as_secs_f64() * self.multiplier.powf(f64::from(attempt));
        // `min` returns `max` for a NaN, which `0 * inf` gives.
        Duration::from_secs_f64(secs.min(max))
    }
}

impl Middleware for RetryMiddleware {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let method = message.method().to_owned();
        let ctx = message.context().cloned();
        let repeatable = self.retry.is_some() || repeatable_call(&message);
        let mut attempt = 0;
        loop {
            let error = match next.run(message.clone()).await {
                Ok(reply) => return Ok(reply),
                Err(error) => error,
            };
            let cancelled = ctx.as_ref().is_some_and(crate::Context::is_cancelled);
            let worth = match &self.retry {
                Some(retry) => retry(&error),
                None => repeatable && is_transient(&error),
            };
            let overlapping = ctx
                .as_ref()
                .is_some_and(crate::tools::attempts::still_running);
            if attempt == self.max_retries || cancelled || overlapping || !worth {
                return Err(error);
            }
            let delay = self.delay(attempt);
            emit(
                Level::WARN,
                &format!(
                    "Request {method} failed (attempt {}/{}): {}. Retrying in {:.1}s...",
                    attempt + 1,
                    self.max_retries + 1,
                    loggable(ctx.as_ref(), &error, self.error_details),
                    delay.as_secs_f64()
                ),
            );
            if !wait(ctx.as_ref(), delay).await {
                return Err(error);
            }
            attempt += 1;
        }
    }
}

/// Whether the default may run this request again: anything but a tool
/// call, or a call of a tool annotated idempotent or read-only.
fn repeatable_call(message: &Message) -> bool {
    if message.method() != "tools/call" {
        return true;
    }
    let name = message
        .params()
        .and_then(|params| params.get("name")?.as_str().map(str::to_owned));
    let tool = name.and_then(|name| message.context()?.server().get_tool(&name));
    tool.and_then(|tool| tool.annotations).is_some_and(|hints| {
        hints.idempotent_hint == Some(true) || hints.read_only_hint == Some(true)
    })
}

/// Waits for `delay`, and returns false when the request is cancelled
/// first.
pub(super) async fn wait(ctx: Option<&crate::Context>, delay: Duration) -> bool {
    let Some(ctx) = ctx else {
        tokio::time::sleep(delay).await;
        return true;
    };
    tokio::select! {
        () = tokio::time::sleep(delay) => true,
        () = ctx.cancelled() => false,
    }
}

/// Whether `error` is a timeout or a dropped or refused connection, which
/// may not happen again.  It is the default of
/// [`RetryMiddleware::retry_if`], and matches Python `FastMCP`'s default of
/// `ConnectionError` and `TimeoutError`: an [`io::Error`] of kind
/// `ConnectionReset`, `ConnectionRefused`, `ConnectionAborted`,
/// `BrokenPipe`, or `TimedOut`, or a [`tokio::time::error::Elapsed`],
/// anywhere in the error's chain of sources.  A JSON-RPC error is never
/// transient.  A TLS failure, a bad URL, and a redirect loop are not
/// either, though an HTTP client reports them as network errors: running
/// the request again changes nothing, and a tool that sends a request would
/// send it again.
pub fn is_transient(error: &RequestError) -> bool {
    causes(error).any(|cause| {
        cause.is::<tokio::time::error::Elapsed>()
            || cause.downcast_ref::<io::Error>().is_some_and(|io| {
                matches!(
                    io.kind(),
                    io::ErrorKind::ConnectionReset
                        | io::ErrorKind::ConnectionRefused
                        | io::ErrorKind::ConnectionAborted
                        | io::ErrorKind::BrokenPipe
                        | io::ErrorKind::TimedOut
                )
            })
    })
}
