//! [`ToolError`] and how a tool's outcome becomes a `tools/call` response.

use std::fmt;

use crate::{ProtocolError, elicitation::InputRequired, protocol, tools::ToolResult};

/// The text an unexpected error or a panic shows the client when the
/// server masks error details.
const MASKED_MESSAGE: &str = "the tool failed with an unexpected error";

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
            Kind::Explicit(message) => f.write_str(message),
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

/// The error a tool reports when its handler panics.
pub(crate) fn panicked() -> ToolError {
    ToolError::new(MASKED_MESSAGE)
}

/// Converts every outcome except input-required.  `mask` hides the text of
/// unexpected errors.
pub(crate) fn complete(
    outcome: Result<ToolResult, ToolError>,
    mask: bool,
) -> Result<Result<protocol::CallToolResponse, ProtocolError>, InputRequired> {
    let message = match outcome.map_err(|error| error.kind) {
        Ok(result) => return Ok(Ok(result.into_protocol().into())),
        Err(Kind::Explicit(message)) => message,
        Err(Kind::Unexpected(error)) => unexpected(&*error, mask),
        Err(Kind::Protocol(error)) => return Ok(Err(error)),
        Err(Kind::InputRequired(request)) => return Err(request),
    };
    let content = vec![protocol::ContentBlock::text(message)];
    Ok(Ok(protocol::CallToolResult::error(content).into()))
}

fn unexpected(error: &(dyn std::error::Error + Send + Sync), mask: bool) -> String {
    tracing::warn!(%error, "a tool failed with an unexpected error");
    if mask {
        MASKED_MESSAGE.to_owned()
    } else {
        error.to_string()
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{ToolError, complete};
    use crate::{
        ProtocolError,
        protocol::{CallToolResponse, CallToolResult, ContentBlock},
        server::logs::Logs,
        tools::ToolResult,
    };

    fn error_result(text: &str) -> CallToolResponse {
        CallToolResult::error(vec![ContentBlock::text(text)]).into()
    }

    #[rstest]
    #[case::ok(Ok(ToolResult::default()), Ok(CallToolResult::success(vec![]).into()))]
    #[case::explicit(Err(ToolError::new("nope")), Ok(error_result("nope")))]
    #[case::unexpected(
        Err(ToolError::from(std::fmt::Error)),
        Ok(error_result("the tool failed with an unexpected error"))
    )]
    #[case::protocol(
        Err(ToolError::protocol(ProtocolError::internal("x"))),
        Err(ProtocolError::internal("x"))
    )]
    fn complete_converts_each_outcome(
        #[case] outcome: Result<ToolResult, ToolError>,
        #[case] response: Result<CallToolResponse, ProtocolError>,
    ) {
        assert_eq!(
            format!("{:?}", complete(outcome, true).ok()),
            format!("{:?}", Some(response))
        );
    }

    #[test]
    fn an_unexpected_error_is_logged() {
        let (logs, _guard) = Logs::capture();

        let _ = complete(Err(ToolError::from(std::fmt::Error)), true);

        assert_eq!(logs.messages(), ["a tool failed with an unexpected error"]);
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
