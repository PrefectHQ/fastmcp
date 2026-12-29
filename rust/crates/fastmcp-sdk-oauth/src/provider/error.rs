//! The errors an [`OAuthProvider`](super::OAuthProvider) returns: the MCP
//! SDK's `RegistrationError`, `AuthorizeError`, and `TokenError`, and a
//! failure that is none of them.

use std::error::Error as StdError;

macro_rules! error_codes {
    ($(#[$meta:meta])* $name:ident { $($(#[$vmeta:meta])* $variant:ident => $text:literal,)+ }) => {
        $(#[$meta])*
        #[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
        #[non_exhaustive]
        pub enum $name {
            $($(#[$vmeta])* $variant,)+
        }

        impl $name {
            /// The code as the error response writes it.
            pub fn as_str(self) -> &'static str {
                match self {
                    $(Self::$variant => $text,)+
                }
            }
        }

        impl std::fmt::Display for $name {
            fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                f.write_str(self.as_str())
            }
        }
    };
}

error_codes! {
    /// The error codes of RFC 7591 section 3.2.2, for a registration.
    RegistrationErrorCode {
        /// A redirect URI is not acceptable.
        InvalidRedirectUri => "invalid_redirect_uri",
        /// A metadata member is not acceptable.
        InvalidClientMetadata => "invalid_client_metadata",
        /// The software statement is not valid.
        InvalidSoftwareStatement => "invalid_software_statement",
        /// The software statement is not approved.
        UnapprovedSoftwareStatement => "unapproved_software_statement",
    }
}

error_codes! {
    /// The error codes of RFC 6749 section 4.1.2.1, for an authorization
    /// request, and RFC 8707's `invalid_target`.
    AuthorizeErrorCode {
        /// The request is missing or repeats a parameter, or is otherwise
        /// malformed.
        InvalidRequest => "invalid_request",
        /// The client may not ask for a code this way.
        UnauthorizedClient => "unauthorized_client",
        /// The resource owner or the server said no.
        AccessDenied => "access_denied",
        /// The server does not issue codes for this response type.
        UnsupportedResponseType => "unsupported_response_type",
        /// A requested scope is not valid.
        InvalidScope => "invalid_scope",
        /// The server failed.
        ServerError => "server_error",
        /// The server cannot answer now.
        TemporarilyUnavailable => "temporarily_unavailable",
        /// The requested resource is not one the server knows.
        InvalidTarget => "invalid_target",
    }
}

error_codes! {
    /// The error codes of RFC 6749 section 5.2, for a token request, and
    /// RFC 8707's `invalid_target`.
    TokenErrorCode {
        /// The request is missing or repeats a parameter, or is otherwise
        /// malformed.
        InvalidRequest => "invalid_request",
        /// The client did not authenticate.
        InvalidClient => "invalid_client",
        /// The code or refresh token is not valid, has expired, or was
        /// issued to another client.
        InvalidGrant => "invalid_grant",
        /// The client may not use this grant.
        UnauthorizedClient => "unauthorized_client",
        /// The server does not support the grant.
        UnsupportedGrantType => "unsupported_grant_type",
        /// A requested scope is not valid.
        InvalidScope => "invalid_scope",
        /// The requested resource is not one the server knows.
        InvalidTarget => "invalid_target",
    }
}

/// An OAuth error a provider returns, which the endpoint sends to the
/// client as it is.
#[derive(Clone, Debug, PartialEq, Eq)]
#[non_exhaustive]
pub struct OAuthError<C> {
    /// The error code.
    pub error: C,
    /// Words for people, which the client may show them.
    pub error_description: Option<String>,
}

impl<C> OAuthError<C> {
    /// The error `error`, described by `description`.
    pub fn new(error: C, description: impl Into<String>) -> Self {
        Self {
            error,
            error_description: Some(description.into()),
        }
    }
}

/// A registration the provider refused.
pub type RegistrationError = OAuthError<RegistrationErrorCode>;
/// An authorization request the provider refused.
pub type AuthorizeError = OAuthError<AuthorizeErrorCode>;
/// A token request the provider refused.
pub type TokenError = OAuthError<TokenErrorCode>;

/// Why a provider did not do what an endpoint asked.
///
/// An endpoint sends the error of its own kind to the client: a
/// [`Registration`](Self::Registration) error from registration, an
/// [`Authorize`](Self::Authorize) error from authorization, and a
/// [`Token`](Self::Token) error from the token endpoint.  Any other error
/// is a failure of the server: the client gets 500, or `server_error` from
/// the authorization endpoint, as Python does with an exception, and the
/// error is logged, never sent.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum ProviderError {
    /// The provider refused a registration.
    #[error("registration refused: {}", .0.error)]
    Registration(RegistrationError),
    /// The provider refused an authorization request.
    #[error("authorization refused: {}", .0.error)]
    Authorize(AuthorizeError),
    /// The provider refused a token request.
    #[error("token request refused: {}", .0.error)]
    Token(TokenError),
    /// The provider failed, for instance because its store could not be
    /// reached.
    #[error("the provider failed: {0}")]
    Failed(#[source] Box<dyn StdError + Send + Sync>),
}

impl ProviderError {
    /// A failure because of `error`.
    pub fn failed(error: impl Into<Box<dyn StdError + Send + Sync>>) -> Self {
        Self::Failed(error.into())
    }
}

impl From<RegistrationError> for ProviderError {
    fn from(error: RegistrationError) -> Self {
        Self::Registration(error)
    }
}

impl From<AuthorizeError> for ProviderError {
    fn from(error: AuthorizeError) -> Self {
        Self::Authorize(error)
    }
}

impl From<TokenError> for ProviderError {
    fn from(error: TokenError) -> Self {
        Self::Token(error)
    }
}
