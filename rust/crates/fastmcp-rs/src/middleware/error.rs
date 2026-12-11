//! [`RequestError`], the error a request carries through the middleware,
//! and how it becomes what the client receives.

use std::fmt;

use rmcp::ErrorData;

use crate::{
    Context, ProtocolError,
    protocol::{CallToolResponse, CallToolResult, ContentBlock},
};

/// A request that failed: in a tool, resource, or prompt handler, in an
/// extension, or in a middleware.
///
/// Middleware sees the error as the handler returned it.  An unexpected
/// error, any [`std::error::Error`] that `?` converted, keeps the original
/// as its [`cause`](Self::cause), so a middleware can retry on a
/// connection error or map an error type to a code of its own.
///
/// The server turns the error into what the client receives once, after
/// the outermost middleware:
///
/// - [`RequestError::new`]'s message is shown to the client, even when the
///   server masks error details: in a `tools/call`, as a result with
///   `isError: true`; in any other request, as an internal error (-32603).
/// - [`RequestError::protocol`]'s JSON-RPC error is sent as it is.  So is an
///   `rmcp` [`ErrorData`] that `?` converted, such as an invalid-params
///   error (-32602).
/// - An unexpected error is logged, and is sent the way a message is, with
///   a generic text instead of its own when the server sets
///   [`mask_error_details`](crate::FastMCP::mask_error_details).
///
/// `RequestError` does not implement [`std::error::Error`], so that the
/// conversion from every error type can exist.
pub struct RequestError {
    kind: Kind,
}

/// What a [`RequestError`] holds, which the handler errors that convert
/// from one map onto their own kinds.
pub(crate) enum Kind {
    Message(String),
    Protocol(ProtocolError),
    Unexpected(Box<dyn std::error::Error + Send + Sync>),
}

impl RequestError {
    /// A failure whose message the client sees.
    pub fn new(message: impl Into<String>) -> Self {
        Self {
            kind: Kind::Message(message.into()),
        }
    }

    /// A JSON-RPC error, sent to the client as it is.
    pub fn protocol(error: ProtocolError) -> Self {
        Self {
            kind: Kind::Protocol(error),
        }
    }

    /// An unexpected error from a handler, which keeps it as its cause.
    /// Unlike the conversion with `?`, an `rmcp` error stays unexpected
    /// here, because a handler's failure is the call's outcome, not the
    /// protocol's.
    pub(crate) fn unexpected(error: Box<dyn std::error::Error + Send + Sync>) -> Self {
        Self {
            kind: Kind::Unexpected(error),
        }
    }

    /// The JSON-RPC error, when the error is one.
    pub fn as_protocol(&self) -> Option<&ProtocolError> {
        match &self.kind {
            Kind::Protocol(error) => Some(error),
            _ => None,
        }
    }

    /// The error that caused this one, when it is unexpected: the
    /// [`std::error::Error`] a handler or a middleware returned with `?`.
    pub fn cause(&self) -> Option<&(dyn std::error::Error + Send + Sync + 'static)> {
        match &self.kind {
            Kind::Unexpected(error) => Some(&**error),
            _ => None,
        }
    }

    /// What the error holds.
    pub(crate) fn into_kind(self) -> Kind {
        self.kind
    }

    /// The `tools/call` response the client receives for this error, as the
    /// server sends it at the end of a request: a protocol error as it is,
    /// and anything else as a result with `isError: true`.  The text of an
    /// unexpected error is logged at warn level, and hidden when the
    /// server of `ctx` sets
    /// [`mask_error_details`](crate::FastMCP::mask_error_details).
    ///
    /// An extension that runs a call outside the request, as the tasks
    /// extension does with [`ToolCallNext`](crate::extension::ToolCallNext),
    /// uses it to store the result the client would have received.
    ///
    /// # Errors
    ///
    /// Returns the protocol error, when the error is one.
    pub fn into_tool_response(self, ctx: &Context) -> Result<CallToolResponse, ProtocolError> {
        self.tool_response(ctx.mask_error_details(), ctx.component())
    }

    /// [`into_tool_response`](Self::into_tool_response), with the server's
    /// masking setting given as `mask` and the tool's name as `name`.
    pub(crate) fn tool_response(
        self,
        mask: bool,
        name: &str,
    ) -> Result<CallToolResponse, ProtocolError> {
        let text = match self.kind {
            Kind::Protocol(error) => return Err(error),
            Kind::Message(message) => message,
            Kind::Unexpected(error) => Subject::Tool.unexpected(&*error, mask, name),
        };
        Ok(CallToolResult::error(vec![ContentBlock::text(text)]).into())
    }

    /// The JSON-RPC error the client receives for a request about
    /// `subject`, named `name`.  `mask` hides the text of an unexpected
    /// error.
    pub(crate) fn into_protocol(self, subject: Subject, mask: bool, name: &str) -> ProtocolError {
        match self.kind {
            Kind::Protocol(error) => error,
            Kind::Message(message) => ProtocolError::internal(message),
            Kind::Unexpected(error) => {
                ProtocolError::internal(subject.unexpected(&*error, mask, name))
            }
        }
    }
}

impl RequestError {
    /// What the client of a server whose masking setting is `mask`
    /// receives for this error in a request about `subject`, as
    /// [`tool_response`](Self::tool_response) and
    /// [`into_protocol`](Self::into_protocol) send it, without logging: the
    /// text of a tool's failure result, or the JSON-RPC error.
    pub(crate) fn shown(
        &self,
        subject: Subject,
        mask: bool,
        name: &str,
    ) -> Result<String, ProtocolError> {
        let text = match &self.kind {
            Kind::Protocol(error) => return Err(error.clone()),
            Kind::Message(message) => message.clone(),
            Kind::Unexpected(_) if mask => subject.masked(name),
            Kind::Unexpected(error) => error.to_string(),
        };
        match subject {
            Subject::Tool => Ok(text),
            _ => Err(ProtocolError::internal(text)),
        }
    }
}

/// What a request's errors are about, which names it in the log and in the
/// masked text.
#[derive(Clone, Copy, Debug)]
pub(crate) enum Subject {
    Tool,
    Resource,
    Prompt,
    Request,
}

impl Subject {
    /// The text the client sees for an unexpected error when the server
    /// masks error details, and for a handler that panicked: Python's,
    /// which names the tool, resource, or prompt `name` and nothing else.
    pub(crate) fn masked(self, name: &str) -> String {
        match self {
            Self::Tool => format!("Error calling tool '{name}'"),
            Self::Resource => format!("Error reading resource '{name}'"),
            Self::Prompt => format!("Error rendering prompt '{name}'"),
            Self::Request => "the request failed with an unexpected error".to_owned(),
        }
    }

    /// Logs an unexpected error, which the client may not see, and returns
    /// the text the client sees.
    fn unexpected(
        self,
        error: &(dyn std::error::Error + Send + Sync),
        mask: bool,
        name: &str,
    ) -> String {
        match self {
            Self::Tool => tracing::warn!(%error, "a tool failed with an unexpected error"),
            Self::Resource => tracing::warn!(%error, "a resource failed with an unexpected error"),
            Self::Prompt => tracing::warn!(%error, "a prompt failed with an unexpected error"),
            Self::Request => tracing::warn!(%error, "a request failed with an unexpected error"),
        }
        if mask {
            self.masked(name)
        } else {
            error.to_string()
        }
    }
}

/// A [`ProtocolError`] reaches the client as that JSON-RPC error, whether
/// or not the server masks error details.
impl From<ProtocolError> for RequestError {
    fn from(error: ProtocolError) -> Self {
        Self::protocol(error)
    }
}

/// Any other error is unexpected, except `rmcp`'s [`ErrorData`], which is
/// already a JSON-RPC error and is sent as one.
impl<E: std::error::Error + Send + Sync + 'static> From<E> for RequestError {
    fn from(error: E) -> Self {
        Self::converted(Box::new(error))
    }
}

impl RequestError {
    /// The body of the conversion with `?`, outside the generic function so
    /// that one copy of it serves every error type.
    fn converted(error: Box<dyn std::error::Error + Send + Sync>) -> Self {
        let kind = match error.downcast::<ErrorData>() {
            Ok(data) => Kind::Protocol(ProtocolError::from(*data)),
            Err(error) => Kind::Unexpected(error),
        };
        Self { kind }
    }
}

impl fmt::Display for RequestError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match &self.kind {
            Kind::Message(message) => f.write_str(message),
            Kind::Protocol(error) => error.fmt(f),
            Kind::Unexpected(error) => error.fmt(f),
        }
    }
}

impl fmt::Debug for RequestError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_tuple("RequestError")
            .field(&self.to_string())
            .finish()
    }
}
