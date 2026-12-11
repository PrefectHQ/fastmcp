//! [`ToolError`] and how a tool's outcome becomes a `tools/call` response.

use std::fmt;

use crate::{
    ProtocolError,
    elicitation::InputRequired,
    middleware::{ErrorKind, RequestError, Subject},
    protocol,
    tools::ToolResult,
};

/// A tool that did not produce a result.
///
/// [`ToolError::new`] makes an error whose message the client sees.  Any
/// [`std::error::Error`] converts into a `ToolError` with `?`, as an
/// unexpected error, whose message is hidden when the server sets
/// [`FastMCP::mask_error_details`](crate::FastMCP::mask_error_details).
/// A [`ProtocolError`] converts into a JSON-RPC error with its own code,
/// as [`ToolError::protocol`] makes.
///
/// `ToolError` does not implement [`std::error::Error`], so that the
/// conversion from every error type can exist.
pub struct ToolError {
    pub(crate) kind: Kind,
}

pub(crate) enum Kind {
    Explicit(String),
    Unexpected(Box<dyn std::error::Error + Send + Sync>),
    Protocol(ProtocolError),
    InputRequired(InputRequired),
    /// The client's answer to a request for input is not one the request
    /// allows.  A tool reports it as a tool error; a prompt or resource,
    /// which has no error result, as invalid params.
    InvalidAnswer(String),
}

impl ToolError {
    /// A tool error with a message for the client, sent as a result with
    /// `isError: true`.
    pub fn new(message: impl Into<String>) -> Self {
        Self {
            kind: Kind::Explicit(message.into()),
        }
    }

    /// A JSON-RPC error instead of a tool result.
    pub fn protocol(error: ProtocolError) -> Self {
        Self {
            kind: Kind::Protocol(error),
        }
    }

    /// The client's answer to a request for input does not fit the request.
    pub(crate) fn invalid_answer(message: impl Into<String>) -> Self {
        Self {
            kind: Kind::InvalidAnswer(message.into()),
        }
    }

    /// The tool is waiting on input from the client.
    pub fn input_required(request: InputRequired) -> Self {
        Self {
            kind: Kind::InputRequired(request),
        }
    }
}

/// A [`ProtocolError`] reaches the client as that JSON-RPC error, whether
/// or not the server masks error details.
impl From<ProtocolError> for ToolError {
    fn from(error: ProtocolError) -> Self {
        Self::protocol(error)
    }
}

/// A tool that calls another tool, through
/// [`ServerHandle::call_tool`](crate::ServerHandle::call_tool), passes on
/// its failure with `?`: a message as a message, a protocol error as a
/// protocol error, and an unexpected error with its cause.
impl From<RequestError> for ToolError {
    fn from(error: RequestError) -> Self {
        let kind = match error.into_kind() {
            ErrorKind::Message(message) => Kind::Explicit(message),
            ErrorKind::Protocol(error) => Kind::Protocol(error),
            ErrorKind::Unexpected(error) => Kind::Unexpected(error),
        };
        Self { kind }
    }
}

impl<E: std::error::Error + Send + Sync + 'static> From<E> for ToolError {
    fn from(error: E) -> Self {
        Self {
            kind: Kind::Unexpected(Box::new(error)),
        }
    }
}

impl fmt::Display for ToolError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match &self.kind {
            Kind::Explicit(message) | Kind::InvalidAnswer(message) => f.write_str(message),
            Kind::Unexpected(error) => error.fmt(f),
            Kind::Protocol(error) => error.fmt(f),
            Kind::InputRequired(_) => f.write_str("the tool is waiting on input from the client"),
        }
    }
}

impl fmt::Debug for ToolError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_tuple("ToolError").field(&self.to_string()).finish()
    }
}

/// The error a tool reports when its handler panics, which names the tool
/// `name`.
pub(crate) fn panicked(name: &str) -> ToolError {
    ToolError::new(Subject::Tool.masked(name))
}

/// Converts every outcome except input-required, keeping a failure as
/// an error, which the server turns into a result with `isError: true`
/// after the middleware has seen it.
pub(crate) fn complete(
    outcome: Result<ToolResult, ToolError>,
) -> Result<Result<protocol::CallToolResponse, RequestError>, InputRequired> {
    match outcome.map_err(|error| error.kind) {
        Ok(result) => Ok(Ok(result.into_protocol().into())),
        Err(Kind::Explicit(message) | Kind::InvalidAnswer(message)) => {
            Ok(Err(RequestError::new(message)))
        }
        Err(Kind::Unexpected(error)) => Ok(Err(RequestError::unexpected(error))),
        Err(Kind::Protocol(error)) => Ok(Err(error.into())),
        Err(Kind::InputRequired(request)) => Err(request),
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{ToolError, complete};
    use crate::{
        ProtocolError,
        middleware::RequestError,
        protocol::{CallToolResponse, CallToolResult, ContentBlock},
        tools::ToolResult,
    };

    fn error_result(text: &str) -> CallToolResponse {
        CallToolResult::error(vec![ContentBlock::text(text)]).into()
    }

    #[rstest]
    #[case::ok(Ok(ToolResult::default()), Ok(CallToolResult::success(vec![]).into()))]
    #[case::explicit(Err(ToolError::new("nope")), Ok(error_result("nope")))]
    #[case::invalid_answer(Err(ToolError::invalid_answer("bad")), Ok(error_result("bad")))]
    #[case::unexpected(
        Err(ToolError::from(std::fmt::Error)),
        Ok(error_result("Error calling tool 't'"))
    )]
    #[case::protocol(
        Err(ToolError::protocol(ProtocolError::internal("x"))),
        Err(ProtocolError::internal("x"))
    )]
    fn each_outcome_reaches_the_client_masked(
        #[case] outcome: Result<ToolResult, ToolError>,
        #[case] response: Result<CallToolResponse, ProtocolError>,
    ) {
        let settled = complete(outcome).ok().map(settle);

        assert_eq!(format!("{settled:?}"), format!("{:?}", Some(response)));
    }

    fn settle(
        response: Result<CallToolResponse, RequestError>,
    ) -> Result<CallToolResponse, ProtocolError> {
        response.or_else(|error| error.tool_response(true, "t"))
    }

    #[test]
    fn an_unexpected_error_keeps_its_cause() {
        let failed = complete(Err(ToolError::from(std::fmt::Error)));

        let error = failed.ok().and_then(Result::err).unwrap();

        assert!(error.cause().unwrap().is::<std::fmt::Error>());
    }

    #[test]
    fn input_required_is_not_an_outcome() {
        let request = crate::elicitation::InputRequired::default();

        assert!(complete(Err(ToolError::input_required(request))).is_err());
    }

    #[rstest]
    #[case::explicit(ToolError::new("nope"), "nope")]
    #[case::unexpected(
        ToolError::from(std::fmt::Error),
        "an error occurred when formatting an argument"
    )]
    #[case::protocol(ToolError::protocol(ProtocolError::internal("x")), "x (-32603)")]
    fn display_shows_the_message(#[case] error: ToolError, #[case] text: &str) {
        assert_eq!(
            (error.to_string(), format!("{error:?}")),
            (text.to_owned(), format!("ToolError({text:?})"))
        );
    }
}
