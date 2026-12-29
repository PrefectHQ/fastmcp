//! [`ResourceError`] and how a failed read becomes a JSON-RPC error.

use std::fmt;

use crate::{
    ProtocolError,
    elicitation::InputRequired,
    middleware::{ErrorKind, RequestError},
    tools::{ToolError, error::Kind as ToolErrorKind},
};

/// A resource that could not be read.  The client receives it as a
/// JSON-RPC error.
///
/// [`ResourceError::new`], [`ResourceError::not_found`], and
/// [`ResourceError::invalid_params`] make errors whose message the client
/// sees.  Any [`std::error::Error`] converts into a `ResourceError` with
/// `?`, as an unexpected error, whose message is hidden when the server
/// sets [`FastMCP::mask_error_details`](crate::FastMCP::mask_error_details).
/// A [`ProtocolError`] converts into that JSON-RPC error, as
/// [`ResourceError::protocol`] makes.  A [`ToolError`] converts too, which
/// is what [`Context::elicit`](crate::Context::elicit) and the other
/// methods that ask for input return, so `?` carries a request for input
/// out of a resource.
///
/// `ResourceError` does not implement [`std::error::Error`], so that the
/// conversion from every error type can exist.
pub struct ResourceError {
    kind: Kind,
}

enum Kind {
    Explicit(String),
    Protocol(ProtocolError),
    Unexpected(Box<dyn std::error::Error + Send + Sync>),
    InputRequired(InputRequired),
}

impl ResourceError {
    /// A failure with a message for the client, sent as an internal error.
    pub fn new(message: impl Into<String>) -> Self {
        Self {
            kind: Kind::Explicit(message.into()),
        }
    }

    /// The resource does not exist.
    pub fn not_found(message: impl Into<String>) -> Self {
        Self::protocol(ProtocolError::not_found(message))
    }

    /// The URI names the resource with a value it does not accept.
    pub fn invalid_params(message: impl Into<String>) -> Self {
        Self::protocol(ProtocolError::invalid_params(message))
    }

    /// A JSON-RPC error of the author's choosing.
    pub fn protocol(error: ProtocolError) -> Self {
        Self {
            kind: Kind::Protocol(error),
        }
    }

    /// The resource is waiting on input from the client.  The client
    /// answers and reads the resource again, and the handler runs from the
    /// top.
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
            Kind::Protocol(error) => RequestError::protocol(error),
            Kind::Unexpected(error) => RequestError::unexpected(error),
            Kind::InputRequired(request) => return Err(request),
        })
    }
}

/// The error the middleware sees: a message or a protocol error as it is,
/// and an unexpected error with its cause.  A request for input is not an
/// error where a round can end with one, so outside a round it is a
/// message.
impl From<ResourceError> for RequestError {
    fn from(error: ResourceError) -> Self {
        let waiting = error.to_string();
        error.into_outcome().unwrap_or_else(|_| Self::new(waiting))
    }
}

/// A resource that calls a tool, through
/// [`ServerHandle::call_tool`](crate::ServerHandle::call_tool), passes on
/// its failure with `?`: a message as a message, a protocol error as a
/// protocol error, and an unexpected error with its cause.
impl From<RequestError> for ResourceError {
    fn from(error: RequestError) -> Self {
        let kind = match error.into_kind() {
            ErrorKind::Message(message) => Kind::Explicit(message),
            ErrorKind::Protocol(error) => Kind::Protocol(error),
            ErrorKind::Unexpected(error) => Kind::Unexpected(error),
        };
        Self { kind }
    }
}

/// A [`ProtocolError`] reaches the client as that JSON-RPC error, whether
/// or not the server masks error details.
impl From<ProtocolError> for ResourceError {
    fn from(error: ProtocolError) -> Self {
        Self::protocol(error)
    }
}

/// A tool error is what [`Context::elicit`](crate::Context::elicit) and the
/// other methods that ask for input return.
impl From<ToolError> for ResourceError {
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

impl<E: std::error::Error + Send + Sync + 'static> From<E> for ResourceError {
    fn from(error: E) -> Self {
        Self {
            kind: Kind::Unexpected(Box::new(error)),
        }
    }
}

impl fmt::Display for ResourceError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match &self.kind {
            Kind::Explicit(message) => f.write_str(message),
            Kind::Protocol(error) => error.fmt(f),
            Kind::Unexpected(error) => error.fmt(f),
            Kind::InputRequired(_) => {
                f.write_str("the resource is waiting on input from the client")
            }
        }
    }
}

impl fmt::Debug for ResourceError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_tuple("ResourceError")
            .field(&self.to_string())
            .finish()
    }
}

/// The error type of the code that `#[resource]` generates to read a
/// function's parameters: a template value that does not parse, or a
/// `State<T>` the server lacks.  It exists so that `?` works on both inside
/// the generated code, while a resource function's own `?` still cannot
/// convert a [`ToolError`].
#[doc(hidden)]
pub struct ParamError(ResourceError);

impl From<ResourceError> for ParamError {
    fn from(error: ResourceError) -> Self {
        Self(error)
    }
}

impl From<ToolError> for ParamError {
    fn from(error: ToolError) -> Self {
        Self(ResourceError::new(error.to_string()))
    }
}

impl From<ParamError> for ResourceError {
    fn from(error: ParamError) -> Self {
        error.0
    }
}

impl fmt::Debug for ParamError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_tuple("ParamError").field(&self.0).finish()
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{ParamError, ResourceError};
    use crate::{
        ProtocolError,
        elicitation::InputRequired,
        middleware::{RequestError, Subject},
        server::logs::Logs,
        tools::ToolError,
    };

    #[rstest]
    #[case::new(ResourceError::new("broke"), false, ProtocolError::internal("broke"))]
    #[case::not_found(
        ResourceError::not_found("gone"),
        true,
        ProtocolError::not_found("gone")
    )]
    #[case::invalid(
        ResourceError::invalid_params("bad"),
        true,
        ProtocolError::invalid_params("bad")
    )]
    #[case::unexpected(
        ResourceError::from(std::fmt::Error),
        false,
        ProtocolError::internal("an error occurred when formatting an argument")
    )]
    #[case::masked(
        ResourceError::from(std::fmt::Error),
        true,
        ProtocolError::internal("Error reading resource 'data://r'")
    )]
    fn errors_become_protocol_errors(
        #[case] error: ResourceError,
        #[case] mask: bool,
        #[case] protocol: ProtocolError,
    ) {
        assert_eq!(
            RequestError::from(error).into_protocol(Subject::Resource, mask, "data://r"),
            protocol
        );
    }

    #[test]
    fn an_unexpected_error_is_logged() {
        let (logs, _guard) = Logs::capture();

        let error = RequestError::from(ResourceError::from(std::fmt::Error));
        let _ = error.into_protocol(Subject::Resource, true, "data://r");

        assert_eq!(
            logs.messages(),
            ["a resource failed with an unexpected error"]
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
        let converted = ResourceError::from(error).into_outcome();

        let settled =
            converted.map(|error| error.into_protocol(Subject::Resource, false, "data://r"));
        assert_eq!(settled.map_err(|_| ()), outcome);
    }

    #[test]
    fn a_request_for_input_outside_a_round_is_a_message() {
        let error = ResourceError::input_required(InputRequired::default());

        let converted = RequestError::from(error);

        assert_eq!(
            converted.into_protocol(Subject::Resource, false, "data://r"),
            ProtocolError::internal("the resource is waiting on input from the client")
        );
    }

    #[rstest]
    #[case::message(ResourceError::new("broke"), "broke")]
    #[case::protocol(ResourceError::not_found("gone"), "gone (-32002)")]
    #[case::input_required(
        ResourceError::input_required(InputRequired::default()),
        "the resource is waiting on input from the client"
    )]
    #[case::unexpected(
        ResourceError::from(std::fmt::Error),
        "an error occurred when formatting an argument"
    )]
    fn display_shows_the_message(#[case] error: ResourceError, #[case] text: &str) {
        assert_eq!(
            (error.to_string(), format!("{error:?}")),
            (text.to_owned(), format!("ResourceError({text:?})"))
        );
    }

    #[test]
    fn missing_state_in_generated_code_is_an_internal_error() {
        let error = ParamError::from(ToolError::new("no State<u8> was registered"));

        assert_eq!(
            (
                format!("{error:?}"),
                RequestError::from(ResourceError::from(error)).into_protocol(
                    Subject::Resource,
                    true,
                    "data://r"
                )
            ),
            (
                "ParamError(ResourceError(\"no State<u8> was registered\"))".to_owned(),
                ProtocolError::internal("no State<u8> was registered")
            )
        );
    }
}
