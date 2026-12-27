//! The errors of the events extension: the JSON-RPC errors a reader, a
//! filter, or a log returns to reach the client as they are, and the errors
//! of declaring and emitting events.

use std::fmt;

use fastmcp::{
    ProtocolError,
    protocol::{ErrorCode, ErrorData},
};
use serde_json::{Value, json};

/// Any error a reader, a filter, or a log returns.  An [`EventError`]
/// reaches the client as it is; every other error reaches it as an internal
/// error, and its text is only logged.
pub type BoxError = Box<dyn std::error::Error + Send + Sync>;

/// The event type, or the webhook subscription, does not exist.
pub const NOT_FOUND: i32 = -32023;
/// The client may not subscribe.
pub const FORBIDDEN: i32 = -32024;
/// The client holds too many subscriptions or streams, or asked for too
/// many verifications.
pub const RESOURCE_EXHAUSTED: i32 = -32025;
/// The server does not offer what was asked, such as push delivery.
pub const UNSUPPORTED: i32 = -32026;
/// A webhook's callback URL could not be verified.
pub const CALLBACK_ENDPOINT_ERROR: i32 = -32027;

/// The codes of a read error that ends a stream or a webhook subscription
/// instead of failing one read.
pub(crate) const TERMINAL_CODES: [i32; 3] = [NOT_FOUND, FORBIDDEN, UNSUPPORTED];

/// A JSON-RPC error that reaches the client as it is, with its code,
/// message, and data.
///
/// A reader or a filter returns one to refuse a subscription: one with
/// [`NOT_FOUND`], [`FORBIDDEN`], or [`UNSUPPORTED`] ends a stream or a
/// webhook subscription, and any other code fails one read.  Every other
/// error is masked, because readers and logs usually fail with an
/// upstream's details, such as a connection string.
#[derive(Clone, Debug, PartialEq)]
pub struct EventError {
    code: i32,
    message: String,
    data: Option<Value>,
}

impl EventError {
    /// An error with `code` and `message`.
    pub fn new(code: i32, message: impl Into<String>) -> Self {
        Self {
            code,
            message: message.into(),
            data: None,
        }
    }

    /// [`NOT_FOUND`]: what the subscription reads no longer exists.
    pub fn not_found(message: impl Into<String>) -> Self {
        Self::new(NOT_FOUND, message)
    }

    /// [`FORBIDDEN`]: the caller may not read these events.
    pub fn forbidden(message: impl Into<String>) -> Self {
        Self::new(FORBIDDEN, message)
    }

    /// [`UNSUPPORTED`]: the server does not offer what was asked.
    pub fn unsupported(message: impl Into<String>) -> Self {
        Self::new(UNSUPPORTED, message)
    }

    /// The error with `data`, which the client receives in its `data` field.
    #[must_use]
    pub fn with_data(mut self, data: Value) -> Self {
        self.data = Some(data);
        self
    }

    /// The JSON-RPC error code.
    pub fn code(&self) -> i32 {
        self.code
    }

    /// The error message.
    pub fn message(&self) -> &str {
        &self.message
    }

    /// The error's data, when it has some.
    pub fn data(&self) -> Option<&Value> {
        self.data.as_ref()
    }

    /// The error as a frame's `error` field carries it.
    pub(crate) fn to_json(&self) -> Value {
        let mut error = json!({ "code": self.code, "message": self.message });
        if let Some(data) = &self.data {
            error["data"] = data.clone();
        }
        error
    }
}

impl fmt::Display for EventError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{} ({})", self.message, self.code)
    }
}

impl std::error::Error for EventError {}

impl From<EventError> for ProtocolError {
    fn from(error: EventError) -> Self {
        ErrorData::new(ErrorCode(error.code), error.message, error.data).into()
    }
}

/// The message a masked error has in a response, as Python's server
/// writes it.
pub(crate) const MASKED_RESPONSE: &str = "Internal server error";
/// The message a masked error has in a stream frame, as Python's
/// extension writes it.
pub(crate) const MASKED_FRAME: &str = "Internal error";

/// `error` as the client sees it: an [`EventError`] as it is, and any other
/// error as an internal error with `masked` as its message.  The other
/// error's text is logged outside the request's span, so a telemetry
/// exporter that records the span's events never sends it on.
pub(crate) fn masked(event: &str, error: &BoxError, masked: &'static str) -> EventError {
    if let Some(error) = error.downcast_ref::<EventError>() {
        return error.clone();
    }
    tracing::error!(parent: None, event, %error, "an events request failed");
    EventError::new(ErrorCode::INTERNAL_ERROR.0, masked)
}

/// What went wrong declaring an event type or a source, or emitting an
/// event.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum Error {
    /// Another event type has the name.
    #[error("an event named {0:?} is already registered")]
    DuplicateEvent(String),
    /// Another source has the name.
    #[error("a source named {0:?} is already registered")]
    DuplicateSource(String),
    /// The event type cannot be served as declared: its payload or argument
    /// schema is not an object's, its name is empty, an `x-mcp-header`
    /// annotation is invalid, or it already has a reader.
    #[error("event {name:?}: {reason}")]
    InvalidEvent {
        /// The event type's name.
        name: String,
        /// What is wrong.
        reason: String,
    },
    /// The event type has a reader, so its history is the upstream's and
    /// nothing is emitted into it.
    #[error("the event {0:?} is read from an upstream; emit is for event types without a reader")]
    HasReader(String),
    /// The payload did not serialize to a JSON object.
    #[error("event {name:?}: the payload must serialize to a JSON object: {reason}")]
    Payload {
        /// The event type's name.
        name: String,
        /// Why it did not.
        reason: String,
    },
    /// The event log failed.
    #[error("logging event {name:?} failed: {source}")]
    Log {
        /// The event type's name.
        name: String,
        /// The log's error.
        source: BoxError,
    },
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::json;

    use super::*;

    #[rstest]
    #[case::not_found(EventError::not_found("gone"), NOT_FOUND)]
    #[case::forbidden(EventError::forbidden("gone"), FORBIDDEN)]
    #[case::unsupported(EventError::unsupported("gone"), UNSUPPORTED)]
    fn constructors_set_the_code(#[case] error: EventError, #[case] code: i32) {
        assert_eq!(
            (error.code(), error.message(), error.data()),
            (code, "gone", None)
        );
    }

    #[test]
    fn an_event_error_becomes_a_protocol_error_with_its_data() {
        let error = EventError::forbidden("no").with_data(json!({"k": 1}));

        let protocol = ProtocolError::from(error.clone());

        assert_eq!(
            (
                protocol.code(),
                protocol.message(),
                protocol.data(),
                error.to_string()
            ),
            (
                FORBIDDEN,
                "no",
                Some(&json!({"k": 1})),
                "no (-32024)".to_owned()
            )
        );
    }

    #[test]
    fn a_frame_error_carries_data_only_when_set() {
        assert_eq!(
            (
                EventError::new(1, "a").to_json(),
                EventError::new(1, "a").with_data(json!(2)).to_json()
            ),
            (
                json!({"code": 1, "message": "a"}),
                json!({"code": 1, "message": "a", "data": 2})
            )
        );
    }

    #[test]
    fn masking_keeps_event_errors_and_hides_the_rest() {
        let own: BoxError = Box::new(EventError::forbidden("no"));
        let other: BoxError = "postgres://admin:hunter2@db failed".into();

        assert_eq!(
            (
                masked("e", &own, MASKED_FRAME),
                masked("e", &other, MASKED_FRAME)
            ),
            (
                EventError::forbidden("no"),
                EventError::new(-32603, "Internal error")
            )
        );
    }
}
