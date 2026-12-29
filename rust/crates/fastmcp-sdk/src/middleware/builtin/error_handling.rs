//! [`ErrorHandlingMiddleware`].

use std::{
    collections::HashMap,
    io,
    sync::{Arc, Mutex, PoisonError},
};

use rmcp::model::{ErrorCode, ErrorData};
use tracing::Level;

use super::{causes, emit, loggable, visible_text};
use crate::{
    ProtocolError,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
};

/// The most entries [`ErrorHandlingMiddleware::error_stats`] holds.
const MAX_ERROR_STATS: usize = 1000;
/// The entry that counts the errors past the cap.
const OTHER_ERROR_STATS: &str = "<other>";

/// The JSON-RPC code and message prefix that [`ErrorHandlingMiddleware`]
/// gives an error: the client receives "prefix: text of the error".
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ErrorClass {
    code: i32,
    prefix: String,
}

impl ErrorClass {
    /// An error class with `code` and `prefix`.
    pub fn new(code: i32, prefix: impl Into<String>) -> Self {
        Self {
            code,
            prefix: prefix.into(),
        }
    }
}

type Classifier = Arc<dyn Fn(&RequestError, &str) -> Option<ErrorClass> + Send + Sync>;
type Callback = Arc<dyn Fn(&RequestError, &str) + Send + Sync>;

/// Logs every error that leaves the rest of the chain, counts it by kind
/// and method, and turns errors into JSON-RPC errors with the codes of
/// Python `FastMCP`'s `ErrorHandlingMiddleware`.  It is that middleware.
///
/// A JSON-RPC error stays as it is.  Any other error becomes one, by what
/// the handler's error wraps (anywhere in its chain of sources):
///
/// - a [`serde_json::Error`]: -32602, "Invalid params".
/// - an [`io::Error`] of kind `NotFound`: for `resources/*`, -32002,
///   "Resource not found"; otherwise -32001, "Not found".
/// - an `io::Error` of kind `PermissionDenied`: -32000, "Permission denied".
/// - an `io::Error` of kind `TimedOut`, or a
///   [`tokio::time::error::Elapsed`]: -32000, "Request timeout".
/// - anything else, including a message: -32603, "Internal error".
///
/// [`classify`](Self::classify) adds classes of your own, which are tried
/// first.
///
/// A tool that fails reaches the middleware as an error, so a failed tool
/// becomes a JSON-RPC error here, where the server alone would send a tool
/// result with `isError` set.  Python does the same.  Call
/// [`keep_errors`](Self::keep_errors) to keep the logging and counting
/// without that change.
///
/// The text after the prefix follows
/// [`mask_error_details`](crate::FastMCP::mask_error_details): the full text
/// when the server does not mask or [`error_details`](Self::error_details)
/// is set, and otherwise only text that the client sees anyway, so a masked
/// error is just its prefix.
#[derive(Clone)]
pub struct ErrorHandlingMiddleware {
    backtrace: bool,
    callback: Option<Callback>,
    keep: bool,
    details: bool,
    classifier: Option<Classifier>,
    stats: Arc<Mutex<HashMap<String, usize>>>,
}

impl std::fmt::Debug for ErrorHandlingMiddleware {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ErrorHandlingMiddleware")
            .field("keep_errors", &self.keep)
            .finish_non_exhaustive()
    }
}

impl Default for ErrorHandlingMiddleware {
    fn default() -> Self {
        Self::new()
    }
}

impl ErrorHandlingMiddleware {
    /// A middleware that logs and transforms errors.
    pub fn new() -> Self {
        Self {
            backtrace: false,
            callback: None,
            keep: false,
            details: false,
            classifier: None,
            stats: Arc::default(),
        }
    }

    /// Adds the backtrace of the task that ran the middleware to each log
    /// message.  It shows where the error was observed, not where it arose.
    #[must_use]
    pub fn include_backtrace(mut self, include: bool) -> Self {
        self.backtrace = include;
        self
    }

    /// Calls `callback` once for each error, with the method that failed,
    /// before the error is transformed.  It gets the original error whatever
    /// the server's masking: it is your code, and decides what to do with
    /// the details.  A panic in it fails the request.
    #[must_use]
    pub fn on_error(
        mut self,
        callback: impl Fn(&RequestError, &str) + Send + Sync + 'static,
    ) -> Self {
        self.callback = Some(Arc::new(callback));
        self
    }

    /// Leaves every error as it is.
    #[must_use]
    pub fn keep_errors(mut self) -> Self {
        self.keep = true;
        self
    }

    /// Puts the full text of an error in the log message and in the JSON-RPC
    /// error, even when the server masks error details.
    #[must_use]
    pub fn error_details(mut self, details: bool) -> Self {
        self.details = details;
        self
    }

    /// Chooses the class of an error from `classifier`, which gets the
    /// error and the method, before the built-in classes.  `None` leaves it
    /// to them.
    #[must_use]
    pub fn classify(
        mut self,
        classifier: impl Fn(&RequestError, &str) -> Option<ErrorClass> + Send + Sync + 'static,
    ) -> Self {
        self.classifier = Some(Arc::new(classifier));
        self
    }

    /// How many errors the middleware has seen, by `"<kind>:<method>"`,
    /// such as `"Not found:tools/call"`.  The kind is `protocol(CODE)` for
    /// a JSON-RPC error, `message` for a failure with a message of its own,
    /// and the class's prefix for any other error.  The map holds at most
    /// 1000 entries; errors past that count together under `<other>`.
    pub fn error_stats(&self) -> HashMap<String, usize> {
        self.stats
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    fn class(&self, error: &RequestError, method: &str) -> ErrorClass {
        self.classifier
            .as_ref()
            .and_then(|classify| classify(error, method))
            .unwrap_or_else(|| builtin_class(error, method))
    }

    pub(super) fn record(&self, key: String) {
        let mut stats = self.stats.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(count) = stats.get_mut(&key) {
            *count += 1;
        } else if stats.len() < MAX_ERROR_STATS - 1 {
            stats.insert(key, 1);
        } else {
            // Methods come from incoming requests, so a client that sends a
            // new one each time must not grow the map without bound.
            *stats.entry(OTHER_ERROR_STATS.to_owned()).or_default() += 1;
        }
    }
}

/// The class of an error by what it wraps.
fn builtin_class(error: &RequestError, method: &str) -> ErrorClass {
    for cause in causes(error) {
        if cause.is::<serde_json::Error>() {
            return ErrorClass::new(-32602, "Invalid params");
        }
        if cause.is::<tokio::time::error::Elapsed>() {
            return ErrorClass::new(-32000, "Request timeout");
        }
        if let Some(class) = cause
            .downcast_ref::<io::Error>()
            .and_then(|io| io_class(io, method))
        {
            return class;
        }
    }
    ErrorClass::new(-32603, "Internal error")
}

/// The class of an I/O error, when its kind has one.
fn io_class(error: &io::Error, method: &str) -> Option<ErrorClass> {
    match error.kind() {
        io::ErrorKind::NotFound if method.starts_with("resources/") => {
            Some(ErrorClass::new(-32002, "Resource not found"))
        }
        io::ErrorKind::NotFound => Some(ErrorClass::new(-32001, "Not found")),
        io::ErrorKind::PermissionDenied => Some(ErrorClass::new(-32000, "Permission denied")),
        io::ErrorKind::TimedOut => Some(ErrorClass::new(-32000, "Request timeout")),
        _ => None,
    }
}

impl Middleware for ErrorHandlingMiddleware {
    async fn on_message(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let method = message.method().to_owned();
        let ctx = message.context().cloned();
        let error = match next.run(message).await {
            Ok(reply) => return Ok(reply),
            Err(error) => error,
        };
        let class = self.class(&error, &method);
        let kind = match (error.as_protocol(), error.cause()) {
            (Some(protocol), _) => format!("protocol({})", protocol.code()),
            (None, None) => "message".to_owned(),
            (None, Some(_)) => class.prefix.clone(),
        };
        self.record(format!("{kind}:{method}"));

        let mut text = format!(
            "Error in {method}: {kind}: {}",
            loggable(ctx.as_ref(), &error, self.details)
        );
        if self.backtrace {
            text.push('\n');
            text.push_str(&std::backtrace::Backtrace::force_capture().to_string());
        }
        emit(Level::ERROR, &text);
        if let Some(callback) = &self.callback {
            callback(&error, &method);
        }

        if self.keep || error.as_protocol().is_some() {
            return Err(error);
        }
        let message = match visible_text(ctx.as_ref(), &error, self.details) {
            Some(text) => format!("{}: {text}", class.prefix),
            None => class.prefix,
        };
        Err(RequestError::protocol(ProtocolError::from(ErrorData::new(
            ErrorCode(class.code),
            message,
            None,
        ))))
    }
}
