//! [`ProxyHooks`]: how a named provider customizes an
//! [`OAuthProxy`](super::OAuthProxy), as Python `FastMCP`'s provider classes
//! override `OAuthProxy`'s methods.

use std::{error::Error as StdError, future::Future, panic::AssertUnwindSafe, pin::Pin, sync::Arc};

use fastmcp::auth::AuthRoute;
use futures::FutureExt as _;
use serde_json::{Map, Value};

use super::{Core, ProxyTransaction, UpstreamTokenSet};
use crate::{AuthorizationParams, ClientInfo, ProviderError};

/// A JSON object, such as a token response or a set of claims.
pub type JsonObject = Map<String, Value>;

/// An error a hook returns.
pub type HookError = Box<dyn StdError + Send + Sync>;

/// Customizes an [`OAuthProxy`](super::OAuthProxy) for one upstream
/// provider.  Every method has a default that does what Python's
/// `OAuthProxy` does, so an implementation overrides only what its
/// provider needs; `()` keeps every default.
pub trait ProxyHooks: Send + Sync + 'static {
    /// The scopes to send with the upstream code exchange, given the scopes
    /// authorized.  By default none, since some providers refuse a scope
    /// there.
    fn prepare_scopes_for_token_exchange(&self, scopes: &[String]) -> Vec<String> {
        let _ = scopes;
        Vec::new()
    }

    /// The scopes to send with an upstream refresh.  By default, the
    /// scopes given.
    fn prepare_scopes_for_upstream_refresh(&self, scopes: &[String]) -> Vec<String> {
        scopes.to_vec()
    }

    /// The scopes of an upstream token response in the form clients use,
    /// such as Azure's scopes without their API prefix.
    fn translate_scopes_from_idp(&self, scopes: Vec<String>) -> Vec<String> {
        scopes
    }

    /// Claims to put in the tokens the proxy issues, under
    /// `upstream_claims`, from the upstream token response.  By default
    /// none.  An error, or a panic, fails the token exchange.
    fn extract_upstream_claims(
        &self,
        tokens: &JsonObject,
    ) -> impl Future<Output = Result<Option<JsonObject>, HookError>> + Send {
        let _ = tokens;
        async { Ok(None) }
    }

    /// The upstream authorization URL for a transaction.  `builder` builds
    /// the default, and a hook may give it a changed transaction.
    fn build_upstream_authorize_url(
        &self,
        transaction: &ProxyTransaction,
        builder: &AuthorizeUrlBuilder<'_>,
    ) -> String {
        builder.build(transaction)
    }

    /// The upstream token the proxy's verifier checks, such as an OIDC ID
    /// token, or `None` for none.  By default, the access token.
    fn verification_token(&self, tokens: &UpstreamTokenSet) -> Option<String> {
        Some(tokens.access_token.clone())
    }

    /// Whether [`verification_token`](Self::verification_token) is not the
    /// access token, so a verified token takes the access token's value,
    /// scopes, and expiry from the upstream tokens.
    fn uses_alternate_verification(&self) -> bool {
        false
    }

    /// Starts an authorization.  `next` does what the proxy does by
    /// default.
    fn authorize(
        &self,
        next: &ProxyAuthorizer,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> impl Future<Output = Result<String, ProviderError>> + Send {
        next.authorize(client, params)
    }

    /// The proxy's routes for an MCP endpoint at `mcp_path`, given the
    /// default ones.
    fn routes(&self, mcp_path: &str, routes: Vec<AuthRoute>) -> Vec<AuthRoute> {
        let _ = mcp_path;
        routes
    }

    /// Called with the MCP endpoint's path and resource URL each time the
    /// proxy's routes are built.
    fn set_mcp_path(&self, mcp_path: &str, resource_url: Option<&str>) {
        let _ = (mcp_path, resource_url);
    }
}

/// Every default.
impl ProxyHooks for () {}

/// Builds the default upstream authorization URL for a transaction, for
/// [`ProxyHooks::build_upstream_authorize_url`].
pub struct AuthorizeUrlBuilder<'a> {
    pub(super) core: &'a Core,
}

impl std::fmt::Debug for AuthorizeUrlBuilder<'_> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("AuthorizeUrlBuilder")
            .finish_non_exhaustive()
    }
}

impl AuthorizeUrlBuilder<'_> {
    /// The URL Python `FastMCP`'s `_build_upstream_authorize_url` builds for
    /// `transaction`.
    pub fn build(&self, transaction: &ProxyTransaction) -> String {
        self.core.default_authorize_url(transaction)
    }
}

/// What an [`OAuthProxy`](super::OAuthProxy) does by default to start an
/// authorization, for [`ProxyHooks::authorize`].
pub struct ProxyAuthorizer {
    pub(super) core: Arc<Core>,
}

impl std::fmt::Debug for ProxyAuthorizer {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ProxyAuthorizer").finish_non_exhaustive()
    }
}

impl ProxyAuthorizer {
    /// Starts a transaction for a checked authorization request and
    /// returns where to send the user: the upstream provider's
    /// authorization endpoint, with the proxy's callback, its own PKCE
    /// challenge, and the transaction ID as the `state`.
    ///
    /// # Errors
    ///
    /// [`ProviderError::Failed`] when the store fails.
    pub async fn authorize(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        self.core.start_transaction(client, params).await
    }
}

type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

/// The object-safe form of [`ProxyHooks`], which the proxy stores.
pub(crate) trait DynHooks: Send + Sync {
    fn prepare_scopes_for_token_exchange(&self, scopes: &[String]) -> Vec<String>;
    fn prepare_scopes_for_upstream_refresh(&self, scopes: &[String]) -> Vec<String>;
    fn translate_scopes_from_idp(&self, scopes: Vec<String>) -> Vec<String>;
    fn extract_upstream_claims<'a>(
        &'a self,
        tokens: &'a JsonObject,
    ) -> BoxFuture<'a, Result<Option<JsonObject>, HookError>>;
    fn build_upstream_authorize_url(
        &self,
        transaction: &ProxyTransaction,
        builder: &AuthorizeUrlBuilder<'_>,
    ) -> String;
    fn verification_token(&self, tokens: &UpstreamTokenSet) -> Option<String>;
    fn uses_alternate_verification(&self) -> bool;
    fn authorize<'a>(
        &'a self,
        next: &'a ProxyAuthorizer,
        client: &'a ClientInfo,
        params: AuthorizationParams,
    ) -> BoxFuture<'a, Result<String, ProviderError>>;
    fn routes(&self, mcp_path: &str, routes: Vec<AuthRoute>) -> Vec<AuthRoute>;
    fn set_mcp_path(&self, mcp_path: &str, resource_url: Option<&str>);
}

impl<H: ProxyHooks> DynHooks for H {
    fn prepare_scopes_for_token_exchange(&self, scopes: &[String]) -> Vec<String> {
        ProxyHooks::prepare_scopes_for_token_exchange(self, scopes)
    }

    fn prepare_scopes_for_upstream_refresh(&self, scopes: &[String]) -> Vec<String> {
        ProxyHooks::prepare_scopes_for_upstream_refresh(self, scopes)
    }

    fn translate_scopes_from_idp(&self, scopes: Vec<String>) -> Vec<String> {
        ProxyHooks::translate_scopes_from_idp(self, scopes)
    }

    fn extract_upstream_claims<'a>(
        &'a self,
        tokens: &'a JsonObject,
    ) -> BoxFuture<'a, Result<Option<JsonObject>, HookError>> {
        Box::pin(ProxyHooks::extract_upstream_claims(self, tokens))
    }

    fn build_upstream_authorize_url(
        &self,
        transaction: &ProxyTransaction,
        builder: &AuthorizeUrlBuilder<'_>,
    ) -> String {
        ProxyHooks::build_upstream_authorize_url(self, transaction, builder)
    }

    fn verification_token(&self, tokens: &UpstreamTokenSet) -> Option<String> {
        ProxyHooks::verification_token(self, tokens)
    }

    fn uses_alternate_verification(&self) -> bool {
        ProxyHooks::uses_alternate_verification(self)
    }

    fn authorize<'a>(
        &'a self,
        next: &'a ProxyAuthorizer,
        client: &'a ClientInfo,
        params: AuthorizationParams,
    ) -> BoxFuture<'a, Result<String, ProviderError>> {
        Box::pin(ProxyHooks::authorize(self, next, client, params))
    }

    fn routes(&self, mcp_path: &str, routes: Vec<AuthRoute>) -> Vec<AuthRoute> {
        ProxyHooks::routes(self, mcp_path, routes)
    }

    fn set_mcp_path(&self, mcp_path: &str, resource_url: Option<&str>) {
        ProxyHooks::set_mcp_path(self, mcp_path, resource_url);
    }
}

/// A hook that panicked.  The proxy fails the request it was serving, as
/// for a hook that returns an error, and keeps any upstream tokens it
/// already stored.
#[derive(Debug, thiserror::Error)]
#[error("the {0} hook panicked")]
pub(crate) struct HookPanicked(&'static str);

/// What `call` to the hook named `hook` returns, or the panic it raised.
pub(crate) fn guard<T>(hook: &'static str, call: impl FnOnce() -> T) -> Result<T, HookPanicked> {
    std::panic::catch_unwind(AssertUnwindSafe(call)).map_err(|_| HookPanicked(hook))
}

/// What the hook named `hook` returns from `call`, or the panic it raised.
/// The call is made inside the future, so a panic before the hook's own
/// future exists is caught too.
pub(crate) async fn guard_async<T>(
    hook: &'static str,
    call: impl Future<Output = T>,
) -> Result<T, HookPanicked> {
    AssertUnwindSafe(call)
        .catch_unwind()
        .await
        .map_err(|_| HookPanicked(hook))
}

/// Why the upstream claims could not be extracted.
#[derive(Debug, thiserror::Error)]
#[error("extracting upstream claims: {0}")]
pub(crate) struct ClaimsError(String);

/// The claims the hook extracts from `tokens`.  A hook that panics fails
/// like one that returns an error: a refresh calls it after the upstream
/// provider may have rotated its refresh token, which must still be
/// stored.
pub(crate) async fn extract_claims(
    hooks: &dyn DynHooks,
    tokens: &JsonObject,
) -> Result<Option<JsonObject>, ClaimsError> {
    let call = async { hooks.extract_upstream_claims(tokens).await };
    match guard_async("extract_upstream_claims", call).await {
        Ok(Ok(claims)) => Ok(claims),
        Ok(Err(error)) => Err(ClaimsError(error.to_string())),
        Err(panicked) => Err(ClaimsError(panicked.to_string())),
    }
}
