//! How a request runs through the middleware.
//!
//! [`run`] is the entry point: it runs a request through a server's
//! middleware and then answers it.  Each middleware is one layer, and a
//! layer nests its hooks as Python `FastMCP`'s `_dispatch_handler` does:
//! `on_message`, then `on_request`, then the method's own hook, whose
//! `next` is the next layer.  The request's answer is the last step.
//!
//! The generic hooks carry the request as a [`Message`] whose parameters
//! have no static type; [`Typed`] turns them back into the operation's own
//! parameters before the method's hook runs, and [`Reply`] carries the
//! result back out the same way.

use std::{marker::PhantomData, sync::Arc};

use futures::FutureExt;
use serde::Serialize;

use super::{
    Answer, DynMiddleware, RequestError, Stack, Subject,
    next::{Continue, Message, MessageNext, Reply},
};
use crate::{
    Context, ProtocolError, ServerHandle,
    server::dispatch::Operation,
    telemetry::{RequestTrace, WeakRequestTrace},
};

tokio::task_local! {
    // Synchronous tool lookups need the guard's actual request, including
    // the values inserted by earlier middleware and the current mount.
    pub(crate) static CURRENT: Context;
}

/// An operation that runs through the middleware.
pub(crate) trait Hooked: Operation {
    /// The request's parameters, as a method's own hook sees them.
    type Params: Clone + Serialize + Send + Sync + 'static;

    /// What the operation's errors are about, which decides how an
    /// unexpected one is masked and logged.
    const SUBJECT: Subject = Subject::Request;

    fn into_params(self) -> Self::Params;

    fn from_params(params: Self::Params) -> Self;

    /// Runs `middleware`'s hook for this method, whose `next` runs `rest`.
    /// A request with no hook of its own goes straight on.
    fn hook(
        middleware: &Arc<dyn DynMiddleware>,
        params: Self::Params,
        ctx: Context,
        rest: Rest<Self>,
    ) -> Answer<'static, Self::Output> {
        let _ = middleware;
        rest.run(params, ctx)
    }

    /// What the client receives for the outcome of the whole chain.
    /// `mask` hides the text of unexpected errors, and the masked text
    /// names `name`, the component the client asked for.
    ///
    /// # Errors
    ///
    /// Returns the JSON-RPC error the client receives.
    fn settle(
        outcome: Result<Self::Output, RequestError>,
        mask: bool,
        name: &str,
    ) -> Result<Self::Output, ProtocolError> {
        outcome.map_err(|error| error.into_protocol(Self::SUBJECT, mask, name))
    }
}

/// Runs `operation` through `server`'s middleware, the first registered
/// outermost, and then answers it.
///
/// Composition calls this with a mounted server's handle, so that the
/// child's middleware runs on the requests its parent delegates to it.
/// The outcome is not yet what the client receives: the caller that owns
/// the response settles it once, with [`Hooked::settle`].
pub(crate) fn run<O: Hooked>(
    server: &ServerHandle,
    operation: O,
    ctx: Context,
) -> Answer<'static, O::Output> {
    run_with_span(server, operation, ctx, None)
}

/// Runs the chain with the span that its terminal route enriches.
/// Only dispatch supplies a span. Repeating `next` in its chain repeats
/// the same route, even when several attempts overlap.
pub(crate) fn run_with_span<O: Hooked>(
    server: &ServerHandle,
    operation: O,
    ctx: Context,
    request_span: Option<&RequestTrace>,
) -> Answer<'static, O::Output> {
    let stack = server.read().middleware.clone();
    let rest: Rest<O> = Rest {
        server: server.clone(),
        stack,
        position: 0,
        request_span: request_span.map(RequestTrace::downgrade),
        operation: PhantomData,
    };
    let track = rest.stack.list.last().is_some_and(|entry| entry.cache);
    let chain = rest.run(operation.into_params(), ctx.clone());
    let chain = CURRENT.scope(ctx.clone(), chain).boxed();
    if track {
        super::builtin::track_response(ctx, chain).boxed()
    } else {
        chain
    }
}

/// The rest of the chain from one middleware on.
pub(crate) struct Rest<O> {
    /// The server whose middleware this is, which answers the request.
    server: ServerHandle,
    stack: Stack,
    position: usize,
    request_span: Option<WeakRequestTrace>,
    operation: PhantomData<fn() -> O>,
}

impl<O> Clone for Rest<O> {
    fn clone(&self) -> Self {
        Self {
            server: self.server.clone(),
            stack: self.stack.clone(),
            position: self.position,
            request_span: self.request_span.clone(),
            operation: PhantomData,
        }
    }
}

impl<O: Hooked> Rest<O> {
    /// Runs the middleware from this one on, and then the answer.
    pub(crate) fn run(&self, params: O::Params, ctx: Context) -> Answer<'static, O::Output> {
        let Some(middleware) = self.stack.get(self.position).cloned() else {
            let server = self.server.clone();
            return crate::telemetry::route(
                server,
                O::from_params(params),
                ctx,
                self.request_span
                    .as_ref()
                    .and_then(WeakRequestTrace::upgrade),
            )
            .boxed();
        };
        let after = Self {
            position: self.position + 1,
            ..self.clone()
        };
        layer(middleware, params, ctx, after).boxed()
    }
}

/// One middleware's hooks around the rest of the chain.
async fn layer<O: Hooked>(
    middleware: Arc<dyn DynMiddleware>,
    params: O::Params,
    ctx: Context,
    rest: Rest<O>,
) -> Result<O::Output, RequestError> {
    let message = Message::new(ctx.method().to_owned(), Some(ctx), Box::new(params));
    let next = Request {
        middleware: Arc::clone(&middleware),
        rest,
    };
    let reply = middleware
        .on_message(message, MessageNext(Arc::new(next)))
        .await?;
    let output = reply.0.downcast::<O::Output>().ok();
    output.map(|output| *output).ok_or_else(foreign)
}

/// After `on_message`: `on_request`, whose `next` is [`Typed`].
struct Request<O> {
    middleware: Arc<dyn DynMiddleware>,
    rest: Rest<O>,
}

impl<O: Hooked> Continue for Request<O> {
    fn run(&self, message: Message) -> Answer<'static, Reply> {
        let middleware = Arc::clone(&self.middleware);
        let next = Typed {
            middleware: Arc::clone(&self.middleware),
            rest: self.rest.clone(),
        };
        let next = MessageNext(Arc::new(next));
        async move { middleware.on_request(message, next).await }.boxed()
    }
}

/// After `on_request`: the method's own hook, whose `next` is the next
/// layer.
struct Typed<O> {
    middleware: Arc<dyn DynMiddleware>,
    rest: Rest<O>,
}

impl<O: Hooked> Continue for Typed<O> {
    fn run(&self, message: Message) -> Answer<'static, Reply> {
        let (ctx, params) = message.into_parts();
        let params = params.into_any().downcast::<O::Params>().ok();
        let Some((ctx, params)) = ctx.zip(params) else {
            return std::future::ready(Err(foreign())).boxed();
        };
        let answer = O::hook(&self.middleware, *params, ctx, self.rest.clone());
        answer.map(|output| output.map(boxed)).boxed()
    }
}

fn boxed<T: Send + 'static>(output: T) -> Reply {
    Reply(Box::new(output))
}

/// The error when a generic hook passes on a message, or returns a reply,
/// that belongs to another kind of request.  The types make that the only
/// way for a request and its result to disagree.
fn foreign() -> RequestError {
    RequestError::protocol(ProtocolError::internal(
        "a middleware passed on a message or a reply of another kind of request",
    ))
}
