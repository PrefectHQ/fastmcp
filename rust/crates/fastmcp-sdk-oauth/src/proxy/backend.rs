//! [`ProxyBackend`]: the [`OAuthProvider`] an [`OAuthProxy`](super::OAuthProxy)
//! serves its authorization server over, which Python `FastMCP`'s
//! `OAuthProxy` methods are.

use std::sync::Arc;

use fastmcp::AccessToken;

use super::{
    Core, failed,
    hooks::{ProxyAuthorizer, guard_async},
};
use crate::{
    AuthorizationCode, AuthorizationParams, ClientInfo, IdentityAssertionParams, OAuthProvider,
    ProviderError, RefreshToken, RevocableToken, TokenResponse,
};

/// The proxy's provider.  The proxy serves its `/revoke` from a second
/// server over a backend with `revocation` set, which loads tokens as
/// Python `FastMCP`'s `RevocationProvider` does: by their signature alone,
/// without the upstream verifier.
#[derive(Debug)]
pub(crate) struct ProxyBackend {
    pub(super) core: Arc<Core>,
    pub(super) revocation: bool,
}

impl OAuthProvider for ProxyBackend {
    async fn get_client(&self, client_id: &str) -> Result<Option<ClientInfo>, ProviderError> {
        self.core.get_client(client_id).await
    }

    async fn register_client(&self, client: ClientInfo) -> Result<(), ProviderError> {
        self.core.register_client(client).await
    }

    async fn authorize(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        let next = ProxyAuthorizer {
            core: self.core.clone(),
        };
        let call = self.core.hooks.authorize(&next, client, params);
        guard_async("authorize", call).await.map_err(failed)?
    }

    async fn load_authorization_code(
        &self,
        client: &ClientInfo,
        code: &str,
    ) -> Result<Option<AuthorizationCode>, ProviderError> {
        self.core.load_authorization_code(client, code).await
    }

    async fn exchange_authorization_code(
        &self,
        client: &ClientInfo,
        code: AuthorizationCode,
    ) -> Result<TokenResponse, ProviderError> {
        self.core.exchange_authorization_code(client, code).await
    }

    async fn load_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> Result<Option<RefreshToken>, ProviderError> {
        if self.revocation {
            return Ok(self.core.signed_refresh_token(client, token));
        }
        self.core.load_refresh_token(client, token).await
    }

    async fn exchange_refresh_token(
        &self,
        client: &ClientInfo,
        token: RefreshToken,
        scopes: Vec<String>,
    ) -> Result<TokenResponse, ProviderError> {
        self.core
            .exchange_refresh_token(client, token, scopes)
            .await
    }

    /// Only the revocation server's `/revoke` loads access tokens: the proxy
    /// verifies the tokens on MCP requests itself, as
    /// [`OAuthProxy`](super::OAuthProxy)'s `verify_token`.
    fn load_access_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<Option<AccessToken>, ProviderError>> + Send {
        std::future::ready(Ok(self.core.signed_access_token(token)))
    }

    async fn exchange_identity_assertion(
        &self,
        client: &ClientInfo,
        params: IdentityAssertionParams,
    ) -> Result<TokenResponse, ProviderError> {
        self.core.exchange_identity_assertion(client, params).await
    }

    async fn revoke_token(&self, token: RevocableToken) -> Result<(), ProviderError> {
        match token {
            RevocableToken::Access(token) => self.core.revoke_access_token(&token).await,
            RevocableToken::Refresh(token) => self.core.revoke_refresh_token(&token).await,
        }
    }
}
