//! Errors from rendering a prompt.

use std::fmt;

use crate::ProtocolError;

/// The text a client sees for an unexpected error when the server masks
/// error details, and for a handler that panicked.
const MASKED_MESSAGE: &str = "the prompt failed with an unexpected error";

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

    /// An argument that is missing or cannot be read.
    pub(crate) fn argument(name: &str, reason: &str) -> Self {
        Self::protocol(ProtocolError::invalid_params(format!(
            "invalid arguments: {name:?} {reason}"
        )))
    }

    /// The JSON-RPC error the client receives.  `mask` hides the text of
    /// unexpected errors.
    pub(crate) fn into_protocol(self, mask: bool) -> ProtocolError {
        match self.kind {
            Kind::Explicit(message) => ProtocolError::internal(message),
            Kind::Unexpected(error) => ProtocolError::internal(unexpected(&*error, mask)),
            Kind::Protocol(error) => error,
        }
    }
}

/// The error a prompt reports when its handler panics.
pub(crate) fn panicked() -> PromptError {
    PromptError::new(MASKED_MESSAGE)
}

fn unexpected(error: &(dyn std::error::Error + Send + Sync), mask: bool) -> String {
    tracing::warn!(%error, "a prompt failed with an unexpected error");
    if mask {
        MASKED_MESSAGE.to_owned()
    } else {
        error.to_string()
    }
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

impl fmt::Display for PromptError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match &self.kind {
            Kind::Explicit(message) => f.write_str(message),
            Kind::Unexpected(error) => error.fmt(f),
            Kind::Protocol(error) => error.fmt(f),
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
    use crate::{ProtocolError, server::logs::Logs};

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
        ProtocolError::internal("the prompt failed with an unexpected error")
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
        panicked(),
        true,
        ProtocolError::internal("the prompt failed with an unexpected error")
    )]
    fn errors_become_protocol_errors(
        #[case] error: PromptError,
        #[case] mask: bool,
        #[case] expected: ProtocolError,
    ) {
        assert_eq!(error.into_protocol(mask), expected);
    }

    #[test]
    fn an_unexpected_error_is_logged() {
        let (logs, _guard) = Logs::capture();

        PromptError::from(std::fmt::Error).into_protocol(true);

        assert_eq!(
            logs.messages(),
            vec!["a prompt failed with an unexpected error"]
        );
    }

    #[rstest]
    #[case::explicit(PromptError::new("nope"), "nope")]
    #[case::unexpected(
        PromptError::from(std::fmt::Error),
        "an error occurred when formatting an argument"
    )]
    #[case::protocol(PromptError::protocol(ProtocolError::internal("x")), "x (-32603)")]
    fn display_shows_the_message(#[case] error: PromptError, #[case] text: &str) {
        assert_eq!(
            (error.to_string(), format!("{error:?}")),
            (text.to_owned(), format!("PromptError({text:?})"))
        );
    }
}
