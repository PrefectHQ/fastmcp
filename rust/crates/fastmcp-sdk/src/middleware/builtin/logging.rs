//! [`LoggingMiddleware`] and [`StructuredLoggingMiddleware`].

use std::{sync::Arc, time::Instant};

use serde_json::Value;
use tracing::Level;

use super::{emit, loggable};
use crate::middleware::{Message, MessageNext, Middleware, Reply, RequestError};

/// How many characters of a payload [`LoggingMiddleware`] logs by default,
/// as in Python `FastMCP`.
const DEFAULT_MAX_PAYLOAD_LENGTH: usize = 1000;

type Serializer = Arc<dyn Fn(&Value) -> Result<String, String> + Send + Sync>;

/// Whether messages are written as JSON objects.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Structured {
    Yes,
    No,
}

/// What the start message says about the request's params.
#[derive(Clone, Copy, Default)]
struct Payload {
    include: bool,
    length: bool,
    tokens: bool,
}

/// What the two logging middleware share: their options and the message
/// format.
#[derive(Clone)]
struct MessageLogger {
    level: Level,
    payload: Payload,
    max_payload_length: Option<usize>,
    methods: Option<Vec<String>>,
    serializer: Option<Serializer>,
    error_details: bool,
    structured: Structured,
}

impl MessageLogger {
    fn new(structured: Structured) -> Self {
        Self {
            level: Level::INFO,
            payload: Payload::default(),
            max_payload_length: (structured == Structured::No)
                .then_some(DEFAULT_MAX_PAYLOAD_LENGTH),
            methods: None,
            serializer: None,
            error_details: false,
            structured,
        }
    }

    async fn run(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        if self
            .methods
            .as_ref()
            .is_some_and(|methods| !methods.iter().any(|m| m == message.method()))
        {
            return next.run(message).await;
        }
        let kind = if message.is_notification() {
            "notification"
        } else {
            "request"
        };
        let method = message.method().to_owned();
        let ctx = message.context().cloned();
        emit(self.level, &self.start(kind, &message));

        let began = Instant::now();
        let reply = next.run(message).await;
        let elapsed = (began.elapsed().as_secs_f64() * 1000.0 * 100.0).round() / 100.0;
        let mut fields = vec![
            ("event", Field::str(format!("{kind}_{}", outcome(&reply)))),
            ("method", Field::str(method)),
            ("source", Field::str("client")),
            ("duration_ms", Field::Float(elapsed)),
        ];
        match &reply {
            Ok(_) => emit(self.level, &self.format(&fields)),
            Err(error) => {
                let text = loggable(ctx.as_ref(), error, self.error_details);
                fields.push(("error", Field::str(text)));
                emit(Level::ERROR, &self.format(&fields));
            }
        }
        reply
    }

    /// The message logged before the request runs.
    fn start(&self, kind: &str, message: &Message) -> String {
        let mut fields = vec![
            ("event", Field::str(format!("{kind}_start"))),
            ("method", Field::str(message.method())),
            ("source", Field::str("client")),
        ];
        if self.payload.include || self.payload.length || self.payload.tokens {
            let payload = self.serialize(message);
            let length = payload.chars().count();
            if self.payload.tokens {
                fields.push(("payload_tokens", Field::Int(length / 4)));
            }
            if self.payload.length {
                fields.push(("payload_length", Field::Int(length)));
            }
            if self.payload.include {
                fields.push(("payload", Field::str(self.cut(payload, length))));
            }
        }
        self.format(&fields)
    }

    /// The payload cut to `max_payload_length` characters, with "..." added
    /// when it was cut.
    fn cut(&self, payload: String, length: usize) -> String {
        match self.max_payload_length {
            Some(max) if length > max => {
                let end = payload
                    .char_indices()
                    .nth(max)
                    .map_or(payload.len(), |(i, _)| i);
                format!("{}...", &payload[..end])
            }
            _ => payload,
        }
    }

    fn serialize(&self, message: &Message) -> String {
        let params = message.params().unwrap_or(Value::Null);
        if let Some(serializer) = &self.serializer {
            match serializer(&params) {
                Ok(text) => return text,
                Err(error) => emit(
                    Level::WARN,
                    &format!(
                        "Failed to serialize payload due to {error}: request {} client.",
                        message.method()
                    ),
                ),
            }
        }
        params.to_string()
    }

    fn format(&self, fields: &[(&'static str, Field)]) -> String {
        if self.structured == Structured::Yes {
            let parts: Vec<String> = fields
                .iter()
                .map(|(key, value)| format!("{}: {}", Value::from(*key), value.json()))
                .collect();
            format!("{{{}}}", parts.join(", "))
        } else {
            let parts: Vec<String> = fields
                .iter()
                .map(|(key, value)| format!("{key}={}", value.render()))
                .collect();
            parts.join(" ")
        }
    }
}

fn outcome<T>(reply: &Result<T, RequestError>) -> &'static str {
    if reply.is_ok() { "success" } else { "error" }
}

/// One value of a log message.
enum Field {
    Text(String),
    Int(usize),
    Float(f64),
}

impl Field {
    fn str(text: impl Into<String>) -> Self {
        Self::Text(text.into())
    }

    /// The value as `key=value` text writes it.
    fn render(&self) -> String {
        match self {
            Self::Text(text) => text.clone(),
            Self::Int(number) => number.to_string(),
            Self::Float(number) => format!("{number:?}"),
        }
    }

    /// The value as Python's `json.dumps` writes it.
    fn json(&self) -> String {
        match self {
            Self::Text(text) => Value::from(text.as_str()).to_string(),
            Self::Int(_) | Self::Float(_) => self.render(),
        }
    }
}

macro_rules! logging_options {
    ($name:ident) => {
        impl $name {
            /// The level of every message except an error, which logs at
            /// `ERROR`.  The default is `INFO`.
            #[must_use]
            pub fn level(mut self, level: Level) -> Self {
                self.0.level = level;
                self
            }

            /// Adds the request's params, as JSON, to the first message of
            /// each request.
            #[must_use]
            pub fn include_payloads(mut self, include: bool) -> Self {
                self.0.payload.include = include;
                self
            }

            /// Adds the length of the params' JSON, in characters.
            #[must_use]
            pub fn include_payload_length(mut self, include: bool) -> Self {
                self.0.payload.length = include;
                self
            }

            /// Adds the length of the params' JSON divided by four, a rough
            /// count of tokens.
            #[must_use]
            pub fn estimate_payload_tokens(mut self, estimate: bool) -> Self {
                self.0.payload.tokens = estimate;
                self
            }

            /// Cuts a logged payload to `max` characters and adds "...".
            /// The length and the token estimate measure the whole payload.
            /// `None` means no limit.
            #[must_use]
            pub fn max_payload_length(mut self, max: Option<usize>) -> Self {
                self.0.max_payload_length = max;
                self
            }

            /// Logs only these JSON-RPC methods, such as `tools/call`.  By
            /// default every method is logged.
            #[must_use]
            pub fn methods<S: Into<String>>(
                mut self,
                methods: impl IntoIterator<Item = S>,
            ) -> Self {
                self.0.methods = Some(methods.into_iter().map(Into::into).collect());
                self
            }

            /// Turns the params into the payload text, in place of JSON.
            /// When it returns an error, the middleware logs a warning and
            /// uses JSON.
            #[must_use]
            pub fn payload_serializer(
                mut self,
                serializer: impl Fn(&Value) -> Result<String, String> + Send + Sync + 'static,
            ) -> Self {
                self.0.serializer = Some(Arc::new(serializer));
                self
            }

            /// Writes the full text of every error even when the server
            /// masks error details.  By default a masking server's errors
            /// appear only as far as the client sees them.
            #[must_use]
            pub fn error_details(mut self, details: bool) -> Self {
                self.0.error_details = details;
                self
            }
        }

        impl Middleware for $name {
            async fn on_message(
                &self,
                message: Message,
                next: MessageNext,
            ) -> Result<Reply, RequestError> {
                self.0.run(message, next).await
            }
        }
    };
}

/// Logs every request and notification as a space-separated list of
/// `key=value` pairs: a start message, then a success or an error message
/// with the duration.  It is Python `FastMCP`'s `LoggingMiddleware`.
///
/// ```text
/// event=request_start method=tools/call source=client
/// event=request_success method=tools/call source=client duration_ms=1.25
/// event=request_error method=tools/call source=client duration_ms=1.25 error=...
/// ```
///
/// The event is `request` or `notification`, then `_start`, `_success`, or
/// `_error`.  The payload options add `payload_tokens`, `payload_length`,
/// and `payload` to the start message; Python's `payload_type` is not
/// logged, because a message here has no type name.  Messages are
/// `tracing` events with the target `fastmcp::middleware`.
#[derive(Clone)]
pub struct LoggingMiddleware(MessageLogger);

impl LoggingMiddleware {
    /// A middleware that logs every message at `INFO`, with no payload.
    pub fn new() -> Self {
        Self(MessageLogger::new(Structured::No))
    }
}

impl Default for LoggingMiddleware {
    fn default() -> Self {
        Self::new()
    }
}

impl std::fmt::Debug for LoggingMiddleware {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("LoggingMiddleware").finish_non_exhaustive()
    }
}

logging_options!(LoggingMiddleware);

/// Logs what [`LoggingMiddleware`] logs, each message as one JSON object
/// for log systems that parse it.  It is Python `FastMCP`'s
/// `StructuredLoggingMiddleware`.  Payloads are not cut unless
/// [`max_payload_length`](Self::max_payload_length) says so.
#[derive(Clone)]
pub struct StructuredLoggingMiddleware(MessageLogger);

impl StructuredLoggingMiddleware {
    /// A middleware that logs every message at `INFO`, with no payload.
    pub fn new() -> Self {
        Self(MessageLogger::new(Structured::Yes))
    }
}

impl Default for StructuredLoggingMiddleware {
    fn default() -> Self {
        Self::new()
    }
}

impl std::fmt::Debug for StructuredLoggingMiddleware {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("StructuredLoggingMiddleware")
            .finish_non_exhaustive()
    }
}

logging_options!(StructuredLoggingMiddleware);
