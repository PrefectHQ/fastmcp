//! Errors from building and serving a server.

use std::fmt;

use rmcp::model::{ErrorCode, ErrorData};
use serde_json::Value;

/// An error from building, freezing, or serving a server.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum Error {
    /// A component takes a `State<T>` parameter, and no `T` was registered
    /// with [`FastMCP::state`](crate::FastMCP::state).
    #[error("{component} needs State<{type_name}>, which was never registered")]
    MissingState {
        /// The name or URI of the component.
        component: String,
        /// The name of the missing type.
        type_name: &'static str,
    },
    /// A skill is not valid.
    #[error(transparent)]
    Skill(#[from] crate::skills::SkillError),
    /// A setting could not be read.
    #[error(transparent)]
    Settings(#[from] crate::transport::SettingsError),
    /// The request-state key cannot be used.
    #[error(transparent)]
    RequestStateKey(#[from] crate::elicitation::RequestStateKeyError),
    /// An I/O operation failed.
    #[error(transparent)]
    Io(#[from] std::io::Error),
    /// The connection to a client failed.
    #[error("the connection failed: {0}")]
    Serve(String),
}

/// A JSON-RPC error, which the client sees as a failed request rather than
/// as a tool result.
#[derive(Clone, Debug, PartialEq)]
pub struct ProtocolError(ErrorData);

impl ProtocolError {
    /// The request's parameters are not valid, for example an unknown name.
    pub fn invalid_params(message: impl Into<String>) -> Self {
        Self(ErrorData::invalid_params(message.into(), None))
    }

    /// The resource the request names does not exist.
    pub fn not_found(message: impl Into<String>) -> Self {
        Self(ErrorData::resource_not_found(message.into(), None))
    }

    /// The server does not implement the method.
    pub fn method_not_found(method: &str) -> Self {
        Self(ErrorData::new(
            ErrorCode::METHOD_NOT_FOUND,
            method.to_owned(),
            None,
        ))
    }

    /// The server failed while handling the request.
    pub fn internal(message: impl Into<String>) -> Self {
        Self(ErrorData::internal_error(message.into(), None))
    }

    /// The JSON-RPC error code.
    pub fn code(&self) -> i32 {
        self.0.code.0
    }

    /// The error message.
    pub fn message(&self) -> &str {
        &self.0.message
    }

    /// The error's `data` value, when it has one.
    pub fn data(&self) -> Option<&Value> {
        self.0.data.as_ref()
    }
}

impl fmt::Display for ProtocolError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{} ({})", self.message(), self.code())
    }
}

impl std::error::Error for ProtocolError {}

impl From<ProtocolError> for ErrorData {
    fn from(error: ProtocolError) -> Self {
        error.0
    }
}

impl From<ErrorData> for ProtocolError {
    fn from(error: ErrorData) -> Self {
        Self(error)
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::ProtocolError;

    #[rstest]
    #[case::invalid_params(ProtocolError::invalid_params("bad"), -32602, "bad")]
    #[case::not_found(ProtocolError::not_found("gone"), -32002, "gone")]
    #[case::method_not_found(ProtocolError::method_not_found("a/b"), -32601, "a/b")]
    #[case::internal(ProtocolError::internal("broke"), -32603, "broke")]
    fn constructors_set_code_and_message(
        #[case] error: ProtocolError,
        #[case] code: i32,
        #[case] message: &str,
    ) {
        assert_eq!(
            (error.code(), error.message(), error.data()),
            (code, message, None)
        );
    }

    #[test]
    fn display_shows_message_and_code() {
        assert_eq!(
            ProtocolError::internal("broke").to_string(),
            "broke (-32603)"
        );
    }
}
