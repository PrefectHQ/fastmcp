//! Errors from rendering a prompt.

use std::fmt;

use crate::{
    ProtocolError,
    elicitation::InputRequired,
    middleware::{ErrorKind, RequestError, Subject},
    tools::{ToolError, error::Kind as ToolErrorKind},
};

/// An error from a prompt handler.  The client receives it as a JSON-RPC
/// error, because a prompt has no error result of its own.
///
/// Any [`std::error::Error`] converts into a `PromptError` with `?`, as an
/// unexpected error whose text [`FastMCP::mask_error_details`] hides.  A
/// [`ProtocolError`] converts into that JSON-RPC error, as
/// [`PromptError::protocol`] makes.  `PromptError` does not implement `std::error::Error` itself, which is
/// what makes that conversion possible.
///
/// [`FastMCP::mask_error_details`]: crate::FastMCP::mask_error_details
pub struct PromptError {
    kind: Kind,
}

enum Kind {
    Explicit(String),
    Unexpected(Box<dyn std::error::Error + Send + Sync>),
    Protocol(ProtocolError),
    InputRequired(InputRequired),
}

impl PromptError {
    /// An error whose message the client sees, even when the server masks
    /// error details.
    pub fn new(message: impl Into<String>) -> Self {
        Self {
            kind: Kind::Explicit(message.into()),
        }
    }

    /// An error sent to the client as this JSON-RPC error.
    pub fn protocol(error: ProtocolError) -> Self {
        Self {
            kind: Kind::Protocol(error),
        }
    }

    /// The prompt is waiting on input from the client.  The client answers
    /// and gets the prompt again, and the handler runs from the top.
    pub fn input_required(request: InputRequired) -> Self {
        Self {
            kind: Kind::InputRequired(request),
        }
    }

    /// The error the middleware sees, or the requests for input that end
    /// the round instead.
    pub(crate) fn into_outcome(self) -> Result<RequestError, InputRequired> {
        Ok(match self.kind {
            Kind::Explicit(message) => RequestError::new(message),
            Kind::Unexpected(error) => RequestError::unexpected(error),
            Kind::Protocol(error) => RequestError::protocol(error),
            Kind::InputRequired(request) => return Err(request),
        })
    }

    /// An argument that is missing or cannot be read.
    pub(crate) fn argument(name: &str, reason: &str) -> Self {
        Self::protocol(ProtocolError::invalid_params(format!(
            "invalid arguments: {name:?} {reason}"
        )))
    }
}

/// The error the middleware sees: a message or a protocol error as it is,
/// and an unexpected error with its cause.  A request for input is not an
/// error where a round can end with one, so outside a round it is a
/// message.
impl From<PromptError> for RequestError {
    fn from(error: PromptError) -> Self {
        let waiting = error.to_string();
        error.into_outcome().unwrap_or_else(|_| Self::new(waiting))
    }
}

/// A prompt that calls a tool, through
/// [`ServerHandle::call_tool`](crate::ServerHandle::call_tool), passes on
/// its failure with `?`: a message as a message, a protocol error as a
/// protocol error, and an unexpected error with its cause.
impl From<RequestError> for PromptError {
    fn from(error: RequestError) -> Self {
        let kind = match error.into_kind() {
            ErrorKind::Message(message) => Kind::Explicit(message),
            ErrorKind::Protocol(error) => Kind::Protocol(error),
            ErrorKind::Unexpected(error) => Kind::Unexpected(error),
        };
        Self { kind }
    }
}

/// The error a prompt reports when its handler panics, which names the
/// prompt `name`.
pub(crate) fn panicked(name: &str) -> PromptError {
    PromptError::new(Subject::Prompt.masked(name))
}

/// A [`ProtocolError`] reaches the client as that JSON-RPC error, whether
/// or not the server masks error details.
impl From<ProtocolError> for PromptError {
    fn from(error: ProtocolError) -> Self {
        Self::protocol(error)
    }
}

impl<E: std::error::Error + Send + Sync + 'static> From<E> for PromptError {
    fn from(error: E) -> Self {
        Self {
            kind: Kind::Unexpected(Box::new(error)),
        }
    }
}

/// A tool error is what [`Context::elicit`](crate::Context::elicit) and the
/// other methods that ask for input return, so `?` carries a request for
/// input out of a prompt as well.
impl From<ToolError> for PromptError {
    fn from(error: ToolError) -> Self {
        let kind = match error.kind {
            ToolErrorKind::Explicit(message) => Kind::Explicit(message),
            ToolErrorKind::Unexpected(error) => Kind::Unexpected(error),
            ToolErrorKind::Protocol(error) => Kind::Protocol(error),
            ToolErrorKind::InvalidAnswer(message) => {
                Kind::Protocol(ProtocolError::invalid_params(message))
            }
            ToolErrorKind::InputRequired(request) => Kind::InputRequired(request),
        };
        Self { kind }
    }
}

impl fmt::Display for PromptError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match &self.kind {
            Kind::Explicit(message) => f.write_str(message),
            Kind::Unexpected(error) => error.fmt(f),
            Kind::Protocol(error) => error.fmt(f),
            Kind::InputRequired(_) => f.write_str("the prompt is waiting on input from the client"),
        }
    }
}

impl fmt::Debug for PromptError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_tuple("PromptError")
            .field(&self.to_string())
            .finish()
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{PromptError, panicked};
    use crate::{
        ProtocolError,
        elicitation::InputRequired,
        middleware::{RequestError, Subject},
        server::logs::Logs,
        tools::ToolError,
    };

    #[rstest]
    #[case::explicit(PromptError::new("nope"), false, ProtocolError::internal("nope"))]
    #[case::explicit_masked(PromptError::new("nope"), true, ProtocolError::internal("nope"))]
    #[case::unexpected(
        PromptError::from(std::fmt::Error),
        false,
        ProtocolError::internal("an error occurred when formatting an argument")
    )]
    #[case::unexpected_masked(
        PromptError::from(std::fmt::Error),
        true,
        ProtocolError::internal("Error rendering prompt 'p'")
    )]
    #[case::protocol(
        PromptError::protocol(ProtocolError::not_found("x")),
        true,
        ProtocolError::not_found("x")
    )]
    #[case::argument(
        PromptError::argument("n", "is missing"),
        true,
        ProtocolError::invalid_params(r#"invalid arguments: "n" is missing"#)
    )]
    #[case::panicked(
        panicked("p"),
        true,
        ProtocolError::internal("Error rendering prompt 'p'")
    )]
    fn errors_become_protocol_errors(
        #[case] error: PromptError,
        #[case] mask: bool,
        #[case] expected: ProtocolError,
    ) {
        assert_eq!(
            RequestError::from(error).into_protocol(Subject::Prompt, mask, "p"),
            expected
        );
    }

    #[test]
    fn an_unexpected_error_is_logged() {
        let (logs, _guard) = Logs::capture();

        RequestError::from(PromptError::from(std::fmt::Error)).into_protocol(
            Subject::Prompt,
            true,
            "p",
        );

        assert_eq!(
            logs.messages(),
            vec!["a prompt failed with an unexpected error"]
        );
    }

    #[rstest]
    #[case::explicit(ToolError::new("nope"), Ok(ProtocolError::internal("nope")))]
    #[case::unexpected(
        ToolError::from(std::fmt::Error),
        Ok(ProtocolError::internal("an error occurred when formatting an argument"))
    )]
    #[case::protocol(
        ToolError::protocol(ProtocolError::not_found("x")),
        Ok(ProtocolError::not_found("x"))
    )]
    #[case::invalid_answer(
        ToolError::invalid_answer("bad"),
        Ok(ProtocolError::invalid_params("bad"))
    )]
    #[case::input_required(ToolError::input_required(InputRequired::default()), Err(()))]
    fn a_tool_error_converts_with_its_meaning(
        #[case] error: ToolError,
        #[case] outcome: Result<ProtocolError, ()>,
    ) {
        let converted = PromptError::from(error).into_outcome();

        let settled = converted.map(|error| error.into_protocol(Subject::Prompt, false, "p"));
        assert_eq!(settled.map_err(|_| ()), outcome);
    }

    #[test]
    fn a_request_for_input_outside_a_round_is_a_message() {
        let error = PromptError::input_required(InputRequired::default());

        let converted = RequestError::from(error);

        assert_eq!(
            converted.into_protocol(Subject::Prompt, false, "p"),
            ProtocolError::internal("the prompt is waiting on input from the client")
        );
    }

    #[rstest]
    #[case::explicit(PromptError::new("nope"), "nope")]
    #[case::unexpected(
        PromptError::from(std::fmt::Error),
        "an error occurred when formatting an argument"
    )]
    #[case::protocol(PromptError::protocol(ProtocolError::internal("x")), "x (-32603)")]
    #[case::input_required(
        PromptError::input_required(InputRequired::default()),
        "the prompt is waiting on input from the client"
    )]
    fn display_shows_the_message(#[case] error: PromptError, #[case] text: &str) {
        assert_eq!(
            (error.to_string(), format!("{error:?}")),
            (text.to_owned(), format!("PromptError({text:?})"))
        );
    }
}
