//! Where a detached [`Context`](crate::Context) sends its log messages and
//! progress.

use std::time::Duration;

use futures::{FutureExt, future::BoxFuture};
use serde_json::Value;

use super::LogLevel;

/// Receives the log messages and progress of a
/// [detached](crate::Context::detached) context, whose request has no client
/// waiting on it: a background task records progress in its task store, for
/// example.  Both methods default to dropping what they receive, and `()`
/// is a sink that drops everything.
///
/// Methods that return a future are written as `async fn` in an
/// implementation.
pub trait ContextSink: Send + Sync + 'static {
    /// A log message at `level` that the request's `_meta` asked for.
    fn log(&self, level: LogLevel, data: Value) -> impl Future<Output = ()> + Send {
        let _ = (level, data);
        std::future::ready(())
    }

    /// A log message from a [named logger](crate::Context::logger).  The
    /// default drops the name and calls [`log`](Self::log).
    fn log_named(
        &self,
        logger: &str,
        level: LogLevel,
        data: Value,
    ) -> impl Future<Output = ()> + Send {
        let _ = logger;
        self.log(level, data)
    }

    /// Progress the handler reported: `progress` out of `total`, when the
    /// total is known, with an optional message.
    fn progress(
        &self,
        progress: f64,
        total: Option<f64>,
        message: Option<String>,
    ) -> impl Future<Output = ()> + Send {
        let _ = (progress, total, message);
        std::future::ready(())
    }

    /// How long the request state of an input round that the detached
    /// handler ends stays valid, in place of the server's
    /// [`request_state_ttl`](crate::FastMCP::request_state_ttl), or `None`
    /// for the server's. A background task can give each round its own
    /// deadline when it signs the request state.
    fn request_state_ttl(&self) -> Option<Duration> {
        None
    }
}

impl ContextSink for () {}

/// The object-safe form of [`ContextSink`] that a context stores.
pub(super) trait DynSink: Send + Sync {
    fn log<'a>(
        &'a self,
        level: LogLevel,
        logger: Option<&'a str>,
        data: Value,
    ) -> BoxFuture<'a, ()>;
    fn progress(
        &self,
        progress: f64,
        total: Option<f64>,
        message: Option<String>,
    ) -> BoxFuture<'_, ()>;
    fn request_state_ttl(&self) -> Option<Duration>;
}

impl<S: ContextSink> DynSink for S {
    fn log<'a>(
        &'a self,
        level: LogLevel,
        logger: Option<&'a str>,
        data: Value,
    ) -> BoxFuture<'a, ()> {
        match logger {
            Some(logger) => ContextSink::log_named(self, logger, level, data).boxed(),
            None => ContextSink::log(self, level, data).boxed(),
        }
    }

    fn progress(
        &self,
        progress: f64,
        total: Option<f64>,
        message: Option<String>,
    ) -> BoxFuture<'_, ()> {
        ContextSink::progress(self, progress, total, message).boxed()
    }

    fn request_state_ttl(&self) -> Option<Duration> {
        ContextSink::request_state_ttl(self)
    }
}
