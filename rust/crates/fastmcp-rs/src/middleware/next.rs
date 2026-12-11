//! What a hook receives to run the rest of the chain: [`Next`] for a
//! method's own hook, and [`Message`], [`MessageNext`], and [`Reply`] for
//! the generic hooks.

use std::{any::Any, borrow::Cow, fmt, sync::Arc};

use futures::future::BoxFuture;
use serde::Serialize;
use serde_json::Value;

use super::RequestError;
use crate::Context;

type Run<P, R> = dyn Fn(P, Context) -> BoxFuture<'static, Result<R, RequestError>> + Send + Sync;

/// The rest of the chain after a method's own hook: the middleware
/// registered after this one, then the request's answer.
///
/// `P` is the request's parameters, `()` for a request that has none, and
/// `R` is its result.  It is cheap to clone, and [`run`](Self::run) can be
/// called more than once, for example to retry.
pub struct Next<P, R> {
    run: Arc<Run<P, R>>,
}

impl<P: 'static, R: 'static> Next<P, R> {
    pub(crate) fn new(
        run: impl Fn(P, Context) -> BoxFuture<'static, Result<R, RequestError>> + Send + Sync + 'static,
    ) -> Self {
        Self { run: Arc::new(run) }
    }

    /// Runs the rest of the chain with `params` and `ctx`.
    ///
    /// # Errors
    ///
    /// Returns the error of the middleware or the answer that failed.
    pub fn run(
        &self,
        params: P,
        ctx: Context,
    ) -> impl Future<Output = Result<R, RequestError>> + Send + use<P, R> {
        (self.run)(params, ctx)
    }
}

impl<P, R> Clone for Next<P, R> {
    fn clone(&self) -> Self {
        Self {
            run: Arc::clone(&self.run),
        }
    }
}

impl<P, R> fmt::Debug for Next<P, R> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Next").finish_non_exhaustive()
    }
}

/// Parameters of any type, which a [`Message`] carries without knowing
/// the type.
pub(crate) trait Params: Any + Send + Sync {
    fn clone_box(&self) -> Box<dyn Params>;
    fn to_json(&self) -> Option<Value>;
    fn into_any(self: Box<Self>) -> Box<dyn Any + Send>;
}

impl<T: Clone + Serialize + Send + Sync + 'static> Params for T {
    fn clone_box(&self) -> Box<dyn Params> {
        Box::new(self.clone())
    }

    fn to_json(&self) -> Option<Value> {
        serde_json::to_value(self)
            .ok()
            .filter(|value| !value.is_null())
    }

    fn into_any(self: Box<Self>) -> Box<dyn Any + Send> {
        self
    }
}

/// A request or a notification, as the generic hooks see it: its method,
/// its context, and its parameters, which they can read but not change.
///
/// Pass it to [`MessageNext::run`] to go on.  It is cheap enough to clone
/// that a hook can keep a copy to run the rest of the chain again.
pub struct Message {
    method: Cow<'static, str>,
    ctx: Option<Context>,
    pub(crate) params: Box<dyn Params>,
}

impl Message {
    pub(crate) fn new(
        method: impl Into<Cow<'static, str>>,
        ctx: Option<Context>,
        params: Box<dyn Params>,
    ) -> Self {
        Self {
            method: method.into(),
            ctx,
            params,
        }
    }

    /// The JSON-RPC method, such as `tools/call` or
    /// `notifications/cancelled`.
    pub fn method(&self) -> &str {
        &self.method
    }

    /// Whether the message is a notification, which has no response.
    pub fn is_notification(&self) -> bool {
        self.ctx.is_none()
    }

    /// The request's context.  `None` for a notification, which is not a
    /// request.
    pub fn context(&self) -> Option<&Context> {
        self.ctx.as_ref()
    }

    /// The parameters as JSON, as the server read them, or `None` when the
    /// message has none.  A list request's cursor is not among them,
    /// because a list's middleware sees the whole list.
    pub fn params(&self) -> Option<Value> {
        self.params.to_json()
    }

    pub(crate) fn into_parts(self) -> (Option<Context>, Box<dyn Params>) {
        (self.ctx, self.params)
    }
}

impl Clone for Message {
    fn clone(&self) -> Self {
        Self {
            method: self.method.clone(),
            ctx: self.ctx.clone(),
            params: self.params.clone_box(),
        }
    }
}

impl fmt::Debug for Message {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Message")
            .field("method", &self.method)
            .field("params", &self.params())
            .finish_non_exhaustive()
    }
}

/// The result of a message as the generic hooks see it, which they return
/// as it is.  A notification's is empty.
pub struct Reply(pub(crate) Box<dyn Any + Send>);

impl fmt::Debug for Reply {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Reply").finish_non_exhaustive()
    }
}

/// The step after a generic hook, which the chain makes for each message.
pub(crate) trait Continue: Send + Sync {
    fn run(&self, message: Message) -> BoxFuture<'static, Result<Reply, RequestError>>;
}

/// The rest of the chain after a generic hook.  It is cheap to clone, and
/// [`run`](Self::run) can be called more than once, for example to retry.
#[derive(Clone)]
pub struct MessageNext(pub(crate) Arc<dyn Continue>);

impl MessageNext {
    /// Runs the rest of the chain with `message`.
    ///
    /// # Errors
    ///
    /// Returns the error of the middleware or the answer that failed.
    pub fn run(
        &self,
        message: Message,
    ) -> impl Future<Output = Result<Reply, RequestError>> + Send + use<> {
        self.0.run(message)
    }
}

impl fmt::Debug for MessageNext {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("MessageNext").finish_non_exhaustive()
    }
}
