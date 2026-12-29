//! Values a handler asks the request for, by type.

use super::{AccessToken, Context};
use crate::{middleware::RequestError, server::State};

/// A value that can be made from the request's [`Context`], so that code
/// shared by many handlers can take what it needs by type, as an axum
/// extractor does.
///
/// Implement it for a type that a handler would otherwise build from the
/// context by hand, such as a per-request database connection or the
/// caller's tenant, and call [`Context::extract`] with it:
///
/// ```
/// use fastmcp::{Context, FromContext, middleware::RequestError};
///
/// /// The tenant that the request's verified access token names.
/// struct Tenant(String);
///
/// impl FromContext for Tenant {
///     async fn from_context(ctx: &Context) -> Result<Self, RequestError> {
///         let token = ctx.access_token().ok_or_else(|| RequestError::new("sign in first"))?;
///         let tenant = token.claims.get("tenant").and_then(|tenant| tenant.as_str());
///         let tenant = tenant.ok_or_else(|| RequestError::new("the token names no tenant"))?;
///         Ok(Self(tenant.to_owned()))
///     }
/// }
///
/// async fn audit(ctx: &Context) -> Result<String, RequestError> {
///     let Tenant(tenant) = ctx.extract().await?;
///     Ok(format!("audited {tenant}"))
/// }
/// # let _ = audit;
/// ```
///
/// `from_context` is `async`, so an extractor can open a connection, and
/// it runs on every call: cache what is expensive with
/// [`Context::insert`].  The attribute macros do not call it for a
/// parameter; take a `Context` and call `ctx.extract()`.
pub trait FromContext: Sized {
    /// Makes the value from `ctx`.
    ///
    /// # Errors
    ///
    /// Returns the error that the caller's handler should fail with.
    fn from_context(ctx: &Context) -> impl Future<Output = Result<Self, RequestError>> + Send;
}

impl Context {
    /// Makes a `T` from this context.  See [`FromContext`].
    ///
    /// # Errors
    ///
    /// Returns the error of `T`'s [`FromContext`] implementation.
    pub async fn extract<T: FromContext>(&self) -> Result<T, RequestError> {
        T::from_context(self).await
    }
}

impl FromContext for Context {
    fn from_context(ctx: &Context) -> impl Future<Output = Result<Self, RequestError>> + Send {
        std::future::ready(Ok(ctx.clone()))
    }
}

impl<T: Clone + Send + Sync + 'static> FromContext for State<T> {
    fn from_context(ctx: &Context) -> impl Future<Output = Result<Self, RequestError>> + Send {
        let name = std::any::type_name::<T>();
        let state = ctx.state::<T>().map(State);
        std::future::ready(
            state.ok_or_else(|| RequestError::new(format!("no State<{name}> was registered"))),
        )
    }
}

/// The access token of the request, failing when it has none.
impl FromContext for AccessToken {
    fn from_context(ctx: &Context) -> impl Future<Output = Result<Self, RequestError>> + Send {
        let token = ctx.access_token();
        let missing = || RequestError::new("the request has no access token");
        std::future::ready(token.ok_or_else(missing))
    }
}

/// `None` when `T` cannot be made, whatever the reason.
impl<T: FromContext> FromContext for Option<T> {
    async fn from_context(ctx: &Context) -> Result<Self, RequestError> {
        Ok(T::from_context(ctx).await.ok())
    }
}
