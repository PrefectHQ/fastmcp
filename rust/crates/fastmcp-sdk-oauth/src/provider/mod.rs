//! The storage an authorization server runs on: the [`OAuthProvider`]
//! trait, the records it keeps, and the errors it returns.

mod error;
mod records;

pub(crate) use self::records::{ProxyRedirects, sha256_hex};

use std::{future::Future, sync::Arc};

use fastmcp::AccessToken;

pub use self::{
    error::{
        AuthorizeError, AuthorizeErrorCode, OAuthError, ProviderError, RegistrationError,
        RegistrationErrorCode, TokenError, TokenErrorCode,
    },
    records::{
        AuthorizationCode, AuthorizationParams, ClientInfo, DEFAULT_GRANT_TYPES,
        IdentityAssertionParams, JWT_BEARER_GRANT_TYPE, RefreshToken, RevocableToken,
        TokenResponse, construct_redirect_uri,
    },
};

/// The clients, codes, and tokens of an authorization server.  It is the
/// MCP SDK's `OAuthAuthorizationServerProvider`, which Python `FastMCP`'s
/// `OAuthProvider` implements, and an
/// [`AuthorizationServer`](crate::AuthorizationServer) serves its
/// endpoints over one.
///
/// The endpoints check every request before they call the provider: the
/// client's credentials, its redirect URI and scopes, the PKCE verifier,
/// and that a code or refresh token belongs to the client that presents
/// it.  The provider stores and issues.  What it must still do itself is
/// in each method's notes; the one rule they share is that an
/// authorization code is good for one exchange only.
pub trait OAuthProvider: Send + Sync + 'static {
    /// The client with `client_id`, or `None` when there is none.  A
    /// confidential client may come back with
    /// [`ClientInfo::client_secret_sha256`] in place of its secret.
    fn get_client(
        &self,
        client_id: &str,
    ) -> impl Future<Output = Result<Option<ClientInfo>, ProviderError>> + Send;

    /// Stores a client that registered itself.  The registration endpoint
    /// already checked its metadata and issued its ID and secret.
    ///
    /// # Errors
    ///
    /// [`ProviderError::Registration`] refuses the registration with that
    /// error.
    fn register_client(
        &self,
        client: ClientInfo,
    ) -> impl Future<Output = Result<(), ProviderError>> + Send;

    /// Where the browser goes next for an authorization request the
    /// endpoint checked: a login page, or straight back to
    /// `params.redirect_uri` with a code, which
    /// [`construct_redirect_uri`] builds.
    ///
    /// # Errors
    ///
    /// [`ProviderError::Authorize`] sends the client back with that error.
    fn authorize(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> impl Future<Output = Result<String, ProviderError>> + Send;

    /// The authorization code `code`, or `None` when there is none.  The
    /// endpoint answers as if there were none when the code belongs to
    /// another client or has expired.
    fn load_authorization_code(
        &self,
        client: &ClientInfo,
        code: &str,
    ) -> impl Future<Output = Result<Option<AuthorizationCode>, ProviderError>> + Send;

    /// Exchanges a code for tokens.  The endpoint checked the client, the
    /// expiry, the redirect URI, and the PKCE verifier.
    ///
    /// Two requests can present the same code at once, and both pass the
    /// endpoint's checks.  The provider must give tokens to one of them
    /// and refuse the other with `invalid_grant`, for instance by removing
    /// the code with an operation that says whether it removed it.
    fn exchange_authorization_code(
        &self,
        client: &ClientInfo,
        code: AuthorizationCode,
    ) -> impl Future<Output = Result<TokenResponse, ProviderError>> + Send;

    /// The refresh token `token`, or `None` when there is none.
    fn load_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> impl Future<Output = Result<Option<RefreshToken>, ProviderError>> + Send;

    /// Exchanges a refresh token for new tokens with `scopes`, each one
    /// the token grants.  A provider that rotates refresh tokens must,
    /// as with codes, let only one of two concurrent exchanges succeed.
    fn exchange_refresh_token(
        &self,
        client: &ClientInfo,
        token: RefreshToken,
        scopes: Vec<String>,
    ) -> impl Future<Output = Result<TokenResponse, ProviderError>> + Send;

    /// The access token `token`, or `None` when it is not valid.  It must
    /// return `None` for an expired token: this is how the server verifies
    /// the bearer token of every MCP request.
    ///
    /// The token's `resource` must be the one its code, refresh token, or
    /// identity assertion request carried, which the endpoints set to this
    /// server's MCP endpoint: the server refuses a token with any other
    /// resource, or with none.
    fn load_access_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<Option<AccessToken>, ProviderError>> + Send;

    /// Revokes a token, and should revoke its pair too: the refresh token
    /// of an access token, or the access token of a refresh token.  The
    /// endpoint checked that the token belongs to the client that asked.
    fn revoke_token(
        &self,
        token: RevocableToken,
    ) -> impl Future<Output = Result<(), ProviderError>> + Send;

    /// Exchanges a SEP-990 identity assertion (an ID-JAG) for an access
    /// token.  The token endpoint calls it only when the server enables the
    /// grant, for a client that registered for it, and a confidential one
    /// unless the server lets public clients use the grant.  The default
    /// refuses with `unsupported_grant_type`.
    ///
    /// The provider must validate the assertion as RFC 7523 section 3 and
    /// SEP-990 section 5.1 say: its signature, `iss`, `exp`, `typ`, an
    /// `aud` that names this server, a `sub`, a `jti` it has not seen, and
    /// a `client_id` claim that names `client`.  It should restrict the
    /// token to the assertion's scopes, not the request's, which the client
    /// controls, and refuse an assertion whose `resource` is not
    /// `params.resource`, this server's MCP endpoint, which the token must
    /// name as its resource.
    fn exchange_identity_assertion(
        &self,
        client: &ClientInfo,
        params: IdentityAssertionParams,
    ) -> impl Future<Output = Result<TokenResponse, ProviderError>> + Send {
        let _ = (client, params);
        async {
            Err(TokenError::new(
                TokenErrorCode::UnsupportedGrantType,
                "The JWT bearer grant is not supported by this authorization server",
            )
            .into())
        }
    }
}

/// A shared provider, so that an application, or several servers, can
/// reach the provider a server stores with.
impl<P: OAuthProvider> OAuthProvider for Arc<P> {
    fn get_client(
        &self,
        client_id: &str,
    ) -> impl Future<Output = Result<Option<ClientInfo>, ProviderError>> + Send {
        (**self).get_client(client_id)
    }

    fn register_client(
        &self,
        client: ClientInfo,
    ) -> impl Future<Output = Result<(), ProviderError>> + Send {
        (**self).register_client(client)
    }

    fn authorize(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> impl Future<Output = Result<String, ProviderError>> + Send {
        (**self).authorize(client, params)
    }

    fn load_authorization_code(
        &self,
        client: &ClientInfo,
        code: &str,
    ) -> impl Future<Output = Result<Option<AuthorizationCode>, ProviderError>> + Send {
        (**self).load_authorization_code(client, code)
    }

    fn exchange_authorization_code(
        &self,
        client: &ClientInfo,
        code: AuthorizationCode,
    ) -> impl Future<Output = Result<TokenResponse, ProviderError>> + Send {
        (**self).exchange_authorization_code(client, code)
    }

    fn load_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> impl Future<Output = Result<Option<RefreshToken>, ProviderError>> + Send {
        (**self).load_refresh_token(client, token)
    }

    fn exchange_refresh_token(
        &self,
        client: &ClientInfo,
        token: RefreshToken,
        scopes: Vec<String>,
    ) -> impl Future<Output = Result<TokenResponse, ProviderError>> + Send {
        (**self).exchange_refresh_token(client, token, scopes)
    }

    fn load_access_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<Option<AccessToken>, ProviderError>> + Send {
        (**self).load_access_token(token)
    }

    fn revoke_token(
        &self,
        token: RevocableToken,
    ) -> impl Future<Output = Result<(), ProviderError>> + Send {
        (**self).revoke_token(token)
    }

    fn exchange_identity_assertion(
        &self,
        client: &ClientInfo,
        params: IdentityAssertionParams,
    ) -> impl Future<Output = Result<TokenResponse, ProviderError>> + Send {
        (**self).exchange_identity_assertion(client, params)
    }
}
