//! How a request travels from rmcp to the code that answers it.
//!
//! Each [`ServerHandler`](rmcp::ServerHandler) method in `handler.rs` is one
//! line: it wraps its request in an [`Operation`] and passes it to
//! [`Handler::dispatch`].  Dispatch builds the request's [`Context`] and its
//! span, and runs the operation through the middleware
//! ([`middleware::run`](crate::middleware::run)), whose last step is the
//! operation's own [`answer`](Operation::answer): the terminal function in
//! the operation's domain module.  The outcome of the whole chain becomes
//! what the client receives once, here, with
//! [`Hooked::settle`](crate::middleware::Hooked::settle).
//!
//! rmcp offers no other place to see typed requests: its HTTP service
//! needs `S: ServerHandler`, and its blanket `Service` impl for every
//! `ServerHandler` rules out a wrapper that sees the raw requests.

use std::{borrow::Cow, panic::AssertUnwindSafe};

use futures::FutureExt;
use rmcp::{ErrorData, RoleServer, service::RequestContext};
use serde::{Serialize, de::DeserializeOwned};
use serde_json::Value;
use tracing::Instrument;

use super::{Options, handler::Handler, identity::Identified};
use crate::{
    Context, ProtocolError,
    context::Incoming,
    middleware::{Hooked, RequestError},
    protocol::{CustomRequest, CustomResult},
    telemetry::{self, RequestTrace},
};

#[cfg(test)]
mod tests;

/// One request the server answers.
pub(crate) trait Operation: Send + Sized + 'static {
    /// The result the request gets.
    type Output: Identified + Send;

    /// The request as its [`Context`] records it.
    fn incoming(&self) -> Incoming<'_>;

    /// The cursor of a list request.  A list is paged after the middleware
    /// chain, as Python `FastMCP` pages it, so that middleware that filters
    /// or adds items sees the whole list.
    fn cursor(&self) -> Option<String> {
        None
    }

    /// The page of `output` that `cursor` names, with the server's cache
    /// hints.  Only a list has pages; any other result is returned as it is.
    ///
    /// # Errors
    ///
    /// Returns invalid params (-32602) for a cursor that is not valid.
    fn page(
        output: Self::Output,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<Self::Output, ProtocolError> {
        let _ = (cursor, options);
        Ok(output)
    }

    /// Answers the request: the terminal function at the end of the
    /// middleware chain.  Its errors keep their cause, so that middleware
    /// sees them as the handler returned them.
    fn answer(
        self,
        ctx: Context,
    ) -> impl Future<Output = Result<Self::Output, RequestError>> + Send;
}

impl super::Frozen {
    /// A request's context, including the transport marker used by auth
    /// checks when a subscription compares its caller's lists.
    pub(crate) fn request_context(
        &self,
        context: RequestContext<RoleServer>,
        incoming: Incoming<'_>,
    ) -> Result<Context, ProtocolError> {
        let ctx = Context::new(context, self, incoming);
        let ctx = ctx.map_err(|error| ProtocolError::internal(error.to_string()))?;
        if self.over_stdio() {
            ctx.insert_internal(crate::auth::OverStdio);
        }
        Ok(ctx)
    }
}

impl Handler {
    /// Answers `operation`: builds its context and span, runs it through
    /// the middleware chain, settles its outcome, pages a list, and names
    /// the server in the result's `_meta`.
    ///
    /// A panic in user code that runs here, such as a span hook, a
    /// middleware, an extension's interceptor, or the `Display` of an
    /// error that settling writes out, is an internal error (-32603).
    /// Without that, the request's task would end with no response, and
    /// the client would wait for one forever.
    pub(crate) async fn dispatch<O: Hooked>(
        &self,
        operation: O,
        context: RequestContext<RoleServer>,
    ) -> Result<O::Output, ErrorData> {
        let cursor = operation.cursor();
        let aborted = self.frozen().abort.clone();
        let ctx = self
            .frozen()
            .request_context(context, operation.incoming())?;
        // Lookups and in-process calls that the chain makes read the caller
        // from this scope; see `auth::checks::caller`.
        let caller = crate::auth::Access::of(&ctx);
        let mut trace = None;
        let answer = async {
            let started = match RequestTrace::start(&ctx) {
                Ok(started) => trace.insert(started),
                Err(error) => return (Err(error), None),
            };
            let chain = crate::middleware::run_with_span(
                ctx.server(),
                operation,
                ctx.clone(),
                Some(started),
            );
            let chain = chain.instrument(started.span());
            let outcome = match crate::sessions::Scope::request(&ctx).await {
                Ok(scope) => scope.run(crate::auth::with_caller(caller, chain)).await,
                Err(error) => Err(error.into()),
            };
            let mask = ctx.mask_error_details();
            let tool = telemetry::tool_failure(outcome.as_ref().err(), mask, ctx.component());
            let output = O::settle(outcome, mask, ctx.component()).and_then(|output| {
                O::page(output, cursor.as_deref(), &ctx.server().read().options)
            });
            (output, tool)
        };
        // A handler sees a cancelled request through its context and may
        // finish, but a handler that ignores it would run on after the HTTP
        // server gave up on its connection, so the answer is dropped when
        // the server aborts.
        let answer = async {
            tokio::select! {
                output = AssertUnwindSafe(answer).catch_unwind() => output,
                () = aborted.cancelled() => Ok((Err(aborted_error()), None)),
            }
        };
        let (output, tool) = answer.await.unwrap_or_else(|_| (Err(panicked()), None));
        if let Some(trace) = trace {
            let finish = || trace.finish(output.as_ref().err(), tool);
            if std::panic::catch_unwind(AssertUnwindSafe(finish)).is_err() {
                let error = panicked();
                trace.failed_hook_panicked(&error);
                return Err(error.into());
            }
        }
        let output = output?;
        Ok(output.identify(&self.frozen().server.info().server_info))
    }

    /// Answers a request that rmcp parses into a typed request but that an
    /// extension serves, such as `tasks/get`: the parameters go to the
    /// extension method of that name as JSON, and its JSON result comes back
    /// as `R`.
    pub(crate) async fn extension_request<P: Serialize, R: DeserializeOwned>(
        &self,
        method: &'static str,
        params: P,
        context: RequestContext<RoleServer>,
    ) -> Result<R, ErrorData> {
        let request = ExtensionRequest {
            method: Cow::Borrowed(method),
            params: serde_json::to_value(params).ok(),
        };
        let result = self.dispatch(request, context).await?;
        Ok(serde_json::from_value(result.0).map_err(|e| invalid_result(&e))?)
    }
}

/// The error of a request whose server aborted before its answer was ready.
fn aborted_error() -> ProtocolError {
    ProtocolError::internal("the server stopped before the request finished")
}

/// The error a request gets when the code answering it panics.
pub(crate) fn panicked() -> ProtocolError {
    ProtocolError::internal("the server panicked while answering the request")
}

/// The error when an extension answers a typed method with JSON that is
/// not that method's result.
fn invalid_result(error: &serde_json::Error) -> ProtocolError {
    ProtocolError::internal(format!("an extension's result is not valid: {error}"))
}

/// A request that an extension serves, by method name.
#[derive(Clone)]
pub(crate) struct ExtensionRequest {
    pub(crate) method: Cow<'static, str>,
    pub(crate) params: Option<Value>,
}

impl From<CustomRequest> for ExtensionRequest {
    fn from(request: CustomRequest) -> Self {
        Self {
            method: Cow::Owned(request.method),
            params: request.params,
        }
    }
}

impl Operation for ExtensionRequest {
    type Output = CustomResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method(self.method.clone())
    }

    async fn answer(self, ctx: Context) -> Result<CustomResult, RequestError> {
        let method = ctx.server().extensions().method(&self.method);
        let method = method.ok_or_else(|| ProtocolError::method_not_found(&self.method))?;
        Ok(CustomResult(method.call(ctx, self.params).await?))
    }
}
