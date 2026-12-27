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
    /// A tool cannot be registered: its input schema has an `x-mcp-header`
    /// annotation that the protocol does not allow, its output schema does
    /// not describe an object, or its app page is not a `ui://` URI.
    #[error("tool {tool}: {reason}")]
    InvalidTool {
        /// The name of the tool.
        tool: String,
        /// What is wrong with it.
        reason: String,
    },
    /// A server extension cannot be registered: its identifier is not
    /// valid or repeats another's, or it serves a method that another
    /// extension or the protocol already does.
    #[error("extension {identifier}: {reason}")]
    InvalidExtension {
        /// The extension's identifier.
        identifier: String,
        /// What is wrong.
        reason: String,
    },
    /// A server extension or a provider failed to start, so the server did
    /// not serve.  A provider's identifier is `provider ` and its type, or
    /// `mounted server ` and the server's name.
    #[error("extension {identifier} failed to start: {source}")]
    ExtensionStart {
        /// The extension's identifier.
        identifier: String,
        /// The error its start returned.
        source: crate::extension::StartError,
    },
    /// An invalid version or an attempt to mix versioned and unversioned entries.
    #[error("{kind} {key}: {reason}")]
    InvalidVersion {
        /// The kind of component.
        kind: &'static str,
        /// The name or URI.
        key: String,
        /// Why registration failed.
        reason: &'static str,
    },
    /// A component has the name or URI of one already registered, and the
    /// server's [`OnDuplicate`](crate::providers::OnDuplicate) is `Error`.
    #[error("a {kind} named {key} is already registered")]
    DuplicateComponent {
        /// `tool`, `resource`, or `prompt`.
        kind: &'static str,
        /// The name or URI.
        key: String,
    },
    /// A mount would make a server serve its own components, directly or
    /// through servers mounted below it, so every request for them would
    /// loop.
    #[error("mounting {child} on {parent} would make {parent} serve its own components")]
    MountLoop {
        /// The server mounted on.
        parent: String,
        /// The server mounted.
        child: String,
    },
    /// A resource's URI template is not valid.
    #[error(transparent)]
    Template(#[from] crate::resources::TemplateError),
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
    /// An auth provider has a route that cannot be served: two routes have
    /// one path, or the HTTP router would read the path as a pattern.
    #[cfg(feature = "http-server")]
    #[error("auth route {path}: {reason}")]
    InvalidAuthRoute {
        /// The route's path.
        path: String,
        /// What is wrong with it.
        reason: &'static str,
    },
    /// A route added with [`FastMCP::route`](crate::FastMCP::route) cannot
    /// be served: its path is not usable, or another route or the MCP
    /// endpoint has it.
    #[cfg(feature = "http-server")]
    #[error("route {path}: {reason}")]
    InvalidRoute {
        /// The route's path.
        path: String,
        /// What is wrong with it.
        reason: &'static str,
    },
    /// The Server Card that [`FastMCP::server_card`](crate::FastMCP::server_card)
    /// configured breaks a constraint of the card schema.
    #[cfg(feature = "http-server")]
    #[error(transparent)]
    InvalidServerCard(#[from] crate::transport::card::ServerCardError),
    /// The connection to a client failed.
    #[error("the connection failed: {0}")]
    Serve(String),
}

/// A JSON-RPC error, which the client sees as a failed request rather than
/// as a tool result.
///
/// A handler can return one with `?` or `.into()`: [`ToolError`],
/// [`ResourceError`], and [`PromptError`] each convert it into an error the
/// client receives with this code, message, and data, even when the server
/// masks error details.  For that conversion to exist next to the one from
/// every [`std::error::Error`], `ProtocolError` does not implement
/// `std::error::Error`.
///
/// [`ToolError`]: crate::tools::ToolError
/// [`ResourceError`]: crate::resources::ResourceError
/// [`PromptError`]: crate::prompts::PromptError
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

    /// The error with `data`, which the client receives in the error's
    /// `data` field.
    #[must_use]
    pub fn with_data(mut self, data: Value) -> Self {
        self.0.data = Some(data);
        self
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
    use serde_json::json;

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
    fn data_is_attached() {
        let error = ProtocolError::not_found("gone").with_data(json!({ "uri": "a://b" }));

        assert_eq!(error.data(), Some(&json!({ "uri": "a://b" })));
    }

    #[test]
    fn display_shows_message_and_code() {
        assert_eq!(
            ProtocolError::internal("broke").to_string(),
            "broke (-32603)"
        );
    }
}
