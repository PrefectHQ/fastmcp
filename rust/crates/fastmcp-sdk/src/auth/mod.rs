//! Bearer token authorization for servers served over HTTP, the resource
//! server side of MCP authorization, as Python `FastMCP`'s `auth=` provides
//! it.
//!
//! An [`AuthProvider`] verifies the bearer token of each request, names the
//! scopes every request needs, and serves the routes clients use to find
//! out how to get a token, such as the RFC 9728 protected resource
//! metadata.  Give one to [`FastMCP::auth`], and the HTTP transport:
//!
//! - answers a request without a bearer token with 401 and a
//!   `WWW-Authenticate` challenge that names the scopes to ask for and, when
//!   the provider serves it, the protected resource metadata URL;
//! - answers a token the provider refuses with 401 and
//!   `error="invalid_token"`, and a token without a required scope with 403
//!   and `error="insufficient_scope"`, each with Python's JSON body;
//! - answers 500 when the provider returns [`VerifyError::Unavailable`]
//!   because it cannot tell; the verifiers in `fastmcp-sdk-auth` refuse the
//!   token instead, as Python's do, so only a custom provider returns it;
//! - and otherwise hands the request on, where
//!   [`Context::access_token`](crate::Context::access_token) returns the
//!   verified token.
//!
//! Authorization covers HTTP only.  Over stdio there is no bearer token, as
//! the MCP spec says, and the server serves every request.
//!
//! The `fastmcp-sdk-auth` crate holds the providers: JWT and introspection
//! verifiers, `RemoteAuthProvider`, `MultiAuth`, and static and debug
//! verifiers for tests.
//!
//! [Auth checks](AuthCheck) decide what a caller who got in may see and
//! use: give a component checks with its `auth` builder method, such as
//! [`Tool::auth`](crate::tools::Tool::auth), or every component with
//! [`AuthMiddleware`].  They need no `http-server` feature; without a
//! token, a check that needs one denies.

#[cfg(feature = "http-server")]
mod bearer;
mod checks;
#[cfg(feature = "http-server")]
mod metadata_url;

#[cfg(feature = "http-server")]
use std::{
    any::{Any, TypeId},
    error::Error as StdError,
    fmt,
    future::Future,
    pin::Pin,
    sync::Arc,
};

#[cfg(feature = "http-server")]
use axum::routing::MethodRouter;

#[cfg(feature = "http-server")]
pub(crate) use self::bearer::Bearer;

#[cfg(feature = "http-server")]
pub(crate) use self::checks::with_caller_calling;
pub(crate) use self::checks::{
    Access, Guarded, Listener, Listing, OverStdio, Touched, caller_tool, current_caller,
    injected_access, with_caller,
};
pub use self::checks::{
    AuthCheck, AuthChecks, AuthContext, AuthMiddleware, AuthorizationError, CheckOutcome,
    Component, InsufficientScopeError, require_roles, require_scopes, restrict_tag,
    run_auth_checks,
};
#[cfg(feature = "http-server")]
pub use self::metadata_url::protected_resource_metadata_url;
#[cfg(feature = "http-server")]
use crate::{AccessToken, FastMCP, protocol::JsonObject};

#[cfg(feature = "http-server")]
/// Why a bearer token was not accepted.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum VerifyError {
    /// The token is not valid: malformed, expired, signed by another key,
    /// for another audience, revoked, or short of a scope the verifier
    /// requires.  The request gets 401 with `error="invalid_token"`.  The
    /// reason is logged at debug level and never sent to the client.
    #[error("invalid token: {0}")]
    Invalid(String),
    /// The provider could not tell whether the token is valid.  The request
    /// gets 500, as Python `FastMCP`'s `TokenVerificationError` does, so a
    /// client does not throw away a token that may be good.  The verifiers
    /// in `fastmcp-sdk-auth` never return it: like Python's, they refuse a
    /// token they cannot check, such as when an introspection endpoint
    /// cannot be reached.
    #[error("token verification unavailable: {0}")]
    Unavailable(#[source] Box<dyn StdError + Send + Sync>),
}

#[cfg(feature = "http-server")]
impl VerifyError {
    /// A token that is not valid, for `reason`.
    pub fn invalid(reason: impl Into<String>) -> Self {
        Self::Invalid(reason.into())
    }

    /// A verification that could not finish because of `error`.
    pub fn unavailable(error: impl Into<Box<dyn StdError + Send + Sync>>) -> Self {
        Self::Unavailable(error.into())
    }
}

#[cfg(feature = "http-server")]
/// An HTTP route that an [`AuthProvider`] serves at an exact path from the
/// server's root, such as `/.well-known/oauth-protected-resource/mcp`.
#[derive(Clone, Debug)]
pub struct AuthRoute {
    path: String,
    handler: MethodRouter,
    public: bool,
}

#[cfg(feature = "http-server")]
impl AuthRoute {
    /// A route that serves `handler` at `path`.  The handler answers every
    /// method it accepts; axum answers 405 for the others unless the handler
    /// is made with `axum::routing::any`.
    ///
    /// The route gets the same Host and Origin checks as the MCP endpoint,
    /// whether [`run_http`](FastMCP::run_http) serves it or an application
    /// merges [`auth_routes`](FastMCP::auth_routes), so a browser page on
    /// another origin cannot send it requests.  That is what a route with
    /// side effects, such as a token or registration endpoint, needs.
    ///
    /// The path is matched exactly.  It must start with `/`, and a segment
    /// that starts with `:` or `*`, or a `{` or `}`, makes serving the
    /// routes an error, because the HTTP router would read it as a
    /// pattern.
    pub fn new(path: impl Into<String>, handler: MethodRouter) -> Self {
        Self {
            path: path.into(),
            handler,
            public: false,
        }
    }

    /// A route that serves public metadata, such as RFC 9728 protected
    /// resource metadata, which browser clients on any origin must be able
    /// to read.  Its GET, HEAD, and OPTIONS requests get Python `FastMCP`'s
    /// Host and Origin checks alone, without the spec's check that an
    /// `Origin` names the `Host`; OPTIONS is included because a browser
    /// sends a CORS preflight before a GET with an `MCP-Protocol-Version`
    /// header.  Every other method gets the endpoint's checks, as
    /// [`new`](Self::new) describes.
    pub fn public(path: impl Into<String>, handler: MethodRouter) -> Self {
        Self {
            public: true,
            ..Self::new(path, handler)
        }
    }

    /// Whether the route serves public metadata, as
    /// [`public`](Self::public) describes.
    pub fn is_public(&self) -> bool {
        self.public
    }

    /// The path the route is served at.
    pub fn path(&self) -> &str {
        &self.path
    }

    /// The handler that answers the route.
    pub fn handler(&self) -> &MethodRouter {
        &self.handler
    }
}

#[cfg(feature = "http-server")]
/// Authenticates the HTTP requests of a server: verifies bearer tokens,
/// says which scopes every request needs, and serves the routes that tell
/// clients how to get a token.  It is Python `FastMCP`'s `AuthProvider`.
///
/// Only [`verify_token`](Self::verify_token) is required.  The defaults
/// are Python's: no required scopes, the required scopes as the supported
/// and challenge scopes, no resource URL, and no routes.  Later versions may
/// add methods with defaults, so adding one is not a breaking change.
pub trait AuthProvider: Send + Sync + 'static {
    /// Verifies a bearer token and returns what the server learned from it.
    ///
    /// # Errors
    ///
    /// [`VerifyError::Invalid`] when the token is not valid, and
    /// [`VerifyError::Unavailable`] when the provider cannot tell.
    fn verify_token(
        &self,
        token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send;

    /// The scopes every request's token must grant.  A token that lacks one
    /// gets 403 and `error="insufficient_scope"`.
    fn required_scopes(&self) -> Vec<String> {
        Vec::new()
    }

    /// The scopes to advertise in protected resource metadata.
    fn scopes_supported(&self) -> Vec<String> {
        self.required_scopes()
    }

    /// The scopes a `WWW-Authenticate` challenge asks a client to request,
    /// for a request that needs `required`, or with `None`, the
    /// server-wide [`required_scopes`](Self::required_scopes).  Override it
    /// to translate scopes for an authorization server that names them
    /// differently, or to ask for optional scopes up front.
    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        required.map_or_else(|| self.required_scopes(), <[String]>::to_vec)
    }

    /// The URL of the protected MCP endpoint served at `mcp_path`, which
    /// protected resource metadata advertises, or `None` when the provider
    /// has no base URL.  `fastmcp_auth::resource_url` builds it from a base
    /// URL as Python does.
    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        let _ = mcp_path;
        None
    }

    /// The routes the provider serves besides the MCP endpoint at
    /// `mcp_path`, such as its protected resource metadata.  It is called
    /// before serving, may be called more than once, and must return the
    /// same routes each time.
    fn routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        let _ = mcp_path;
        Vec::new()
    }

    /// The routes of [`routes`](Self::routes) under `/.well-known/`, which
    /// an application that mounts the MCP endpoint under a prefix serves at
    /// its root, where RFC 8414 and RFC 9728 put them.
    fn well_known_routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        let routes = self.routes(mcp_path).into_iter();
        routes
            .filter(|route| route.path.starts_with("/.well-known/"))
            .collect()
    }

    /// What identifies the provider's trust source, such as its issuer and
    /// key set URL, without its credentials.  `fastmcp_auth::MultiAuth`
    /// hashes it into the ID of a source that has no explicit name, so two
    /// providers for the same issuer get the same ID and a provider keeps
    /// its ID across restarts.  The default names the provider's type.
    fn source_descriptor(&self) -> JsonObject {
        let mut descriptor = JsonObject::new();
        descriptor.insert("provider".into(), std::any::type_name::<Self>().into());
        descriptor
    }
}

#[cfg(feature = "http-server")]
type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

#[cfg(feature = "http-server")]
/// The object-safe form of [`AuthProvider`], which [`DynAuthProvider`]
/// stores.
trait ErasedAuthProvider: Any + Send + Sync {
    fn dyn_verify_token<'a>(
        &'a self,
        token: &'a str,
    ) -> BoxFuture<'a, Result<AccessToken, VerifyError>>;
    fn dyn_required_scopes(&self) -> Vec<String>;
    fn dyn_scopes_supported(&self) -> Vec<String>;
    fn dyn_challenge_scopes(&self, required: Option<&[String]>) -> Vec<String>;
    fn dyn_resource_url(&self, mcp_path: &str) -> Option<String>;
    fn dyn_routes(&self, mcp_path: &str) -> Vec<AuthRoute>;
    fn dyn_well_known_routes(&self, mcp_path: &str) -> Vec<AuthRoute>;
    fn dyn_source_descriptor(&self) -> JsonObject;
    fn dyn_type_id(&self) -> TypeId;
}

#[cfg(feature = "http-server")]
impl<P: AuthProvider> ErasedAuthProvider for P {
    fn dyn_verify_token<'a>(
        &'a self,
        token: &'a str,
    ) -> BoxFuture<'a, Result<AccessToken, VerifyError>> {
        Box::pin(AuthProvider::verify_token(self, token))
    }

    fn dyn_required_scopes(&self) -> Vec<String> {
        AuthProvider::required_scopes(self)
    }

    fn dyn_scopes_supported(&self) -> Vec<String> {
        AuthProvider::scopes_supported(self)
    }

    fn dyn_challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        AuthProvider::challenge_scopes(self, required)
    }

    fn dyn_resource_url(&self, mcp_path: &str) -> Option<String> {
        AuthProvider::resource_url(self, mcp_path)
    }

    fn dyn_routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        AuthProvider::routes(self, mcp_path)
    }

    fn dyn_well_known_routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        AuthProvider::well_known_routes(self, mcp_path)
    }

    fn dyn_source_descriptor(&self) -> JsonObject {
        AuthProvider::source_descriptor(self)
    }

    fn dyn_type_id(&self) -> TypeId {
        TypeId::of::<P>()
    }
}

#[cfg(feature = "http-server")]
/// Any [`AuthProvider`], behind an `Arc`, so that a server or a provider
/// that composes others, such as `fastmcp_auth::MultiAuth`, can hold
/// providers of different types.  Cloning it shares the provider.
#[derive(Clone)]
pub struct DynAuthProvider(Arc<dyn ErasedAuthProvider>);

#[cfg(feature = "http-server")]
impl DynAuthProvider {
    /// Wraps `provider`.  A `DynAuthProvider` is returned as it is rather
    /// than wrapped again.
    pub fn new(provider: impl AuthProvider) -> Self {
        Self::unwrapped(Arc::new(provider))
    }

    /// The `DynAuthProvider` inside `provider` when it is one, or
    /// `provider` itself.  It is not generic, so one test of each case
    /// covers it for every provider type.
    fn unwrapped(provider: Arc<dyn ErasedAuthProvider>) -> Self {
        let any: &dyn Any = &*provider;
        match any.downcast_ref::<Self>() {
            Some(inner) => inner.clone(),
            None => Self(provider),
        }
    }

    /// Whether the provider inside is a `T`.
    pub fn is<T: AuthProvider>(&self) -> bool {
        self.0.dyn_type_id() == TypeId::of::<T>()
    }
}

#[cfg(feature = "http-server")]
impl fmt::Debug for DynAuthProvider {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_tuple("DynAuthProvider").finish_non_exhaustive()
    }
}

#[cfg(feature = "http-server")]
impl AuthProvider for DynAuthProvider {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        self.0.dyn_verify_token(token).await
    }

    fn required_scopes(&self) -> Vec<String> {
        self.0.dyn_required_scopes()
    }

    fn scopes_supported(&self) -> Vec<String> {
        self.0.dyn_scopes_supported()
    }

    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        self.0.dyn_challenge_scopes(required)
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        self.0.dyn_resource_url(mcp_path)
    }

    fn routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        self.0.dyn_routes(mcp_path)
    }

    fn well_known_routes(&self, mcp_path: &str) -> Vec<AuthRoute> {
        self.0.dyn_well_known_routes(mcp_path)
    }

    fn source_descriptor(&self) -> JsonObject {
        self.0.dyn_source_descriptor()
    }
}

#[cfg(feature = "http-server")]
impl FastMCP {
    /// Requires a bearer token, which `provider` verifies, on every request
    /// that comes over HTTP, as Python `FastMCP`'s `auth=` does.
    /// [`serve_http`](Self::serve_http) and [`run_http`](Self::run_http)
    /// also serve the provider's routes, such as
    /// `/.well-known/oauth-protected-resource/mcp`, from the root; an
    /// application that mounts [`http_service_with`](Self::http_service_with)
    /// itself serves them with [`auth_routes`](Self::auth_routes).  Over stdio and
    /// in memory there is no bearer token, and this changes nothing.
    ///
    /// A server that is already serving keeps the provider it started with
    /// until its HTTP service is made again.
    #[must_use]
    pub fn auth(self, provider: impl AuthProvider) -> Self {
        let provider = DynAuthProvider::new(provider);
        self.handle().update(crate::server::Changed::NONE, |c| {
            c.options.auth = Some(provider);
        });
        self
    }

    /// The provider that [`auth`](Self::auth) set.
    pub(crate) fn auth_provider(&self) -> Option<DynAuthProvider> {
        self.handle().read().options.auth.clone()
    }

    /// The routes of the provider that [`auth`](Self::auth) set, for an MCP
    /// endpoint at `mcp_path`, each checked as [`AuthRoute::new`] says.
    pub(crate) fn provider_routes(&self, mcp_path: &str) -> Result<Vec<AuthRoute>, crate::Error> {
        let routes = self.auth_provider().map(|p| p.routes(mcp_path));
        let routes = routes.unwrap_or_default();
        let mut seen = std::collections::HashSet::new();
        for route in &routes {
            let refuse = |reason| crate::Error::InvalidAuthRoute {
                path: route.path.clone(),
                reason,
            };
            if let Some(reason) = crate::transport::route_path_problem(&route.path) {
                return Err(refuse(reason));
            }
            if !seen.insert(crate::transport::route_key(&route.path)) {
                return Err(refuse("two routes have this path"));
            }
        }
        Ok(routes)
    }
}

#[cfg(feature = "http-server")]
#[cfg(test)]
pub(crate) mod tests;
