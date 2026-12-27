//! Middleware: code that runs around every request the server answers, the
//! port of Python `FastMCP`'s `Middleware`.
//!
//! A middleware implements [`Middleware`], overriding the hooks it needs;
//! every hook has a default that passes the request on.  Register one with
//! [`FastMCP::middleware`].  The first registered runs first, outermost.
//!
//! Within one middleware, a request runs through three hooks, each wrapping
//! the next: [`on_message`](Middleware::on_message) for every message,
//! then [`on_request`](Middleware::on_request) or
//! [`on_notification`](Middleware::on_notification), then the hook for its
//! method, such as [`on_call_tool`](Middleware::on_call_tool), whose `next`
//! runs the next middleware.  The last `next` answers the request.
//!
//! The generic hooks see a [`Message`] they can read but not change, and an
//! opaque [`Reply`]; they can fail a request, observe it, time it, or run
//! it again.  A method's own hook gets the typed request and result: it can
//! change the request before passing it on, change the result, or answer
//! without calling `next` at all.
//!
//! Errors travel through the chain as [`RequestError`]s that keep what
//! caused them, so a middleware sees a tool's failure as an error, not as a
//! result with `isError`.  The server turns the error into what the client
//! receives once, after the outermost middleware, and only there hides the
//! details of unexpected errors when
//! [`mask_error_details`](FastMCP::mask_error_details) is set.

mod builtin;
mod chain;
mod error;
mod hooks;
mod next;
pub(crate) mod notification;
#[cfg(test)]
mod tests;

use std::{fmt, sync::Arc};

use futures::{FutureExt, future::BoxFuture};

pub use self::builtin::{
    Access, CacheMethod, CacheStatistics, DereferenceRefsMiddleware, DetailedTimingMiddleware,
    ErrorClass, ErrorHandlingMiddleware, InjectedTool, LoggingMiddleware,
    ResponseCachingMiddleware, ResponseLimitingMiddleware, RetryMiddleware,
    StructuredLoggingMiddleware, TimingMiddleware, ToolInjectionMiddleware, ToolTimeoutMiddleware,
    Usage, UsageMiddleware, UsageRecorder, UserId, is_transient,
};
pub(crate) use self::builtin::{InjectedCall, prevent_caching, timed_out_message, within};
#[cfg(feature = "rate-limit")]
pub use self::builtin::{RateLimitingMiddleware, SlidingWindowRateLimitingMiddleware};
pub(crate) use self::chain::{CURRENT, Hooked, run, run_with_span};
pub(crate) use self::error::{Kind as ErrorKind, Subject};
pub use self::{
    error::RequestError,
    next::{Message, MessageNext, Next, Reply},
};
use crate::{
    Context, FastMCP,
    protocol::{
        CallToolRequestParams, CallToolResponse, CompleteRequestParams, CompleteResult,
        DiscoverResult, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
    server::changes::Changed,
};

/// Code that runs around the requests a server answers.
///
/// Every hook has a default that passes the request on unchanged, so a
/// middleware implements only the hooks it needs, with `async fn`.  A
/// hook's `next` runs the rest of the chain: the hooks after it, the
/// middleware registered after this one, and then the request's answer.
/// A hook may call `next` once, more than once, or not at all.
///
/// List hooks see every item of the list.  The server cuts the page a
/// client asked for after the outermost middleware returns, so a
/// middleware that removes or adds items never leaves a page short.
pub trait Middleware: Send + Sync + 'static {
    /// Runs around every message: each request, and each notification
    /// over stdio.  Over Streamable HTTP, rmcp answers a notification
    /// without passing it to the server, so no hook sees it.
    /// The default calls `next`.
    fn on_message(
        &self,
        message: Message,
        next: MessageNext,
    ) -> impl Future<Output = Result<Reply, RequestError>> + Send {
        next.run(message)
    }

    /// Runs around every request, inside [`on_message`](Self::on_message).
    /// The default calls `next`.
    fn on_request(
        &self,
        message: Message,
        next: MessageNext,
    ) -> impl Future<Output = Result<Reply, RequestError>> + Send {
        next.run(message)
    }

    /// Runs around every notification from the client over stdio, inside
    /// [`on_message`](Self::on_message).  A notification has no response,
    /// so an error returned here is logged and goes no further.  The
    /// default calls `next`.
    fn on_notification(
        &self,
        message: Message,
        next: MessageNext,
    ) -> impl Future<Output = Result<Reply, RequestError>> + Send {
        next.run(message)
    }

    /// Runs around `server/discover`.  The default calls `next`.
    fn on_discover(
        &self,
        ctx: Context,
        next: Next<(), DiscoverResult>,
    ) -> impl Future<Output = Result<DiscoverResult, RequestError>> + Send {
        next.run((), ctx)
    }

    /// Runs around `tools/call`.  `next` returns what the tool, or an
    /// extension's interceptor, answered: a result, an input-required
    /// result, or a task.  A tool's failure arrives as an error.  The
    /// default calls `next`.
    fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> impl Future<Output = Result<CallToolResponse, RequestError>> + Send {
        next.run(params, ctx)
    }

    /// Decides whether the client may read a resource, without reading it.
    /// The server calls it for each `resources/read`, before
    /// [`on_read_resource`](Self::on_read_resource), even when a middleware
    /// overrides that hook, and an error refuses the read.  `skills/list`,
    /// `skills/get`, and `resources/directory/read` call it for each file
    /// of each skill, and leave out a skill with a file it refuses.
    /// `resources/list` does not call it.  The default allows every read.
    fn check_resource_access(
        &self,
        params: &ReadResourceRequestParams,
        ctx: &Context,
    ) -> impl Future<Output = Result<(), RequestError>> + Send {
        let _ = (params, ctx);
        std::future::ready(Ok(()))
    }

    /// Runs around `resources/read`.  The default calls `next`.
    fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> impl Future<Output = Result<ReadResourceResponse, RequestError>> + Send {
        next.run(params, ctx)
    }

    /// Runs around `prompts/get`.  The default calls `next`.
    fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> impl Future<Output = Result<GetPromptResponse, RequestError>> + Send {
        next.run(params, ctx)
    }

    /// Runs around `tools/list`, with every tool.  The default calls `next`.
    fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> impl Future<Output = Result<Vec<Tool>, RequestError>> + Send {
        next.run((), ctx)
    }

    /// Runs around `resources/list`, with every resource.  The default
    /// calls `next`.
    fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<Resource>>,
    ) -> impl Future<Output = Result<Vec<Resource>, RequestError>> + Send {
        next.run((), ctx)
    }

    /// Runs around `resources/templates/list`, with every template.  The
    /// default calls `next`.
    fn on_list_resource_templates(
        &self,
        ctx: Context,
        next: Next<(), Vec<ResourceTemplate>>,
    ) -> impl Future<Output = Result<Vec<ResourceTemplate>, RequestError>> + Send {
        next.run((), ctx)
    }

    /// Runs around `prompts/list`, with every prompt.  The default calls
    /// `next`.
    fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<Prompt>>,
    ) -> impl Future<Output = Result<Vec<Prompt>, RequestError>> + Send {
        next.run((), ctx)
    }

    /// Runs around `completion/complete`.  The default calls `next`.
    fn on_complete(
        &self,
        params: CompleteRequestParams,
        ctx: Context,
        next: Next<CompleteRequestParams, CompleteResult>,
    ) -> impl Future<Output = Result<CompleteResult, RequestError>> + Send {
        next.run(params, ctx)
    }
}

/// The object-safe form of [`Middleware`] that the server stores.
pub(crate) trait DynMiddleware: Send + Sync {
    fn on_message(&self, message: Message, next: MessageNext) -> Answer<'_, Reply>;
    fn on_request(&self, message: Message, next: MessageNext) -> Answer<'_, Reply>;
    fn on_notification(&self, message: Message, next: MessageNext) -> Answer<'_, Reply>;
    fn on_discover(
        &self,
        ctx: Context,
        next: Next<(), DiscoverResult>,
    ) -> Answer<'_, DiscoverResult>;
    fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Answer<'_, CallToolResponse>;
    fn check_resource_access<'a>(
        &'a self,
        params: &'a ReadResourceRequestParams,
        ctx: &'a Context,
    ) -> Answer<'a, ()>;
    fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Answer<'_, ReadResourceResponse>;
    fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Answer<'_, GetPromptResponse>;
    fn on_list_tools(&self, ctx: Context, next: Next<(), Vec<Tool>>) -> Answer<'_, Vec<Tool>>;
    fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<Resource>>,
    ) -> Answer<'_, Vec<Resource>>;
    fn on_list_resource_templates(
        &self,
        ctx: Context,
        next: Next<(), Vec<ResourceTemplate>>,
    ) -> Answer<'_, Vec<ResourceTemplate>>;
    fn on_list_prompts(&self, ctx: Context, next: Next<(), Vec<Prompt>>)
    -> Answer<'_, Vec<Prompt>>;
    fn on_complete(
        &self,
        params: CompleteRequestParams,
        ctx: Context,
        next: Next<CompleteRequestParams, CompleteResult>,
    ) -> Answer<'_, CompleteResult>;
}

/// What a boxed hook returns.
pub(crate) type Answer<'a, T> = BoxFuture<'a, Result<T, RequestError>>;

impl<M: Middleware> DynMiddleware for M {
    fn on_message(&self, message: Message, next: MessageNext) -> Answer<'_, Reply> {
        Middleware::on_message(self, message, next).boxed()
    }

    fn on_request(&self, message: Message, next: MessageNext) -> Answer<'_, Reply> {
        Middleware::on_request(self, message, next).boxed()
    }

    fn on_notification(&self, message: Message, next: MessageNext) -> Answer<'_, Reply> {
        Middleware::on_notification(self, message, next).boxed()
    }

    fn on_discover(
        &self,
        ctx: Context,
        next: Next<(), DiscoverResult>,
    ) -> Answer<'_, DiscoverResult> {
        Middleware::on_discover(self, ctx, next).boxed()
    }

    fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Answer<'_, CallToolResponse> {
        Middleware::on_call_tool(self, params, ctx, next).boxed()
    }

    fn check_resource_access<'a>(
        &'a self,
        params: &'a ReadResourceRequestParams,
        ctx: &'a Context,
    ) -> Answer<'a, ()> {
        Middleware::check_resource_access(self, params, ctx).boxed()
    }

    fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Answer<'_, ReadResourceResponse> {
        Middleware::on_read_resource(self, params, ctx, next).boxed()
    }

    fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Answer<'_, GetPromptResponse> {
        Middleware::on_get_prompt(self, params, ctx, next).boxed()
    }

    fn on_list_tools(&self, ctx: Context, next: Next<(), Vec<Tool>>) -> Answer<'_, Vec<Tool>> {
        Middleware::on_list_tools(self, ctx, next).boxed()
    }

    fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<Resource>>,
    ) -> Answer<'_, Vec<Resource>> {
        Middleware::on_list_resources(self, ctx, next).boxed()
    }

    fn on_list_resource_templates(
        &self,
        ctx: Context,
        next: Next<(), Vec<ResourceTemplate>>,
    ) -> Answer<'_, Vec<ResourceTemplate>> {
        Middleware::on_list_resource_templates(self, ctx, next).boxed()
    }

    fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<Prompt>>,
    ) -> Answer<'_, Vec<Prompt>> {
        Middleware::on_list_prompts(self, ctx, next).boxed()
    }

    fn on_complete(
        &self,
        params: CompleteRequestParams,
        ctx: Context,
        next: Next<CompleteRequestParams, CompleteResult>,
    ) -> Answer<'_, CompleteResult> {
        Middleware::on_complete(self, params, ctx, next).boxed()
    }
}

/// One registered middleware, with its type's name for `Debug`.
#[derive(Clone)]
pub(crate) struct Entry {
    name: &'static str,
    pub(crate) middleware: Arc<dyn DynMiddleware>,
    /// The middleware when it is an
    /// [`AuthMiddleware`](crate::auth::AuthMiddleware), which an earlier
    /// one reads to name every scope a caller lacks, and an injector asks
    /// whether its tools are allowed.
    auth: Option<Arc<crate::auth::AuthMiddleware>>,
    /// The middleware when it is a [`ToolInjectionMiddleware`], which an
    /// `AuthMiddleware` asks for the tool a call reaches.
    injector: Option<Arc<ToolInjectionMiddleware>>,
    /// Track request-dependent work from the outermost layer for a response cache.
    cache: bool,
}

/// A server's middleware, the first registered first.  It is cheap to
/// clone, so a request clones it out of the registry and runs it without
/// holding the registry's lock.
#[derive(Clone)]
pub(crate) struct Stack {
    list: Arc<[Entry]>,
}

/// Whether every middleware's
/// [`check_resource_access`](Middleware::check_resource_access) allows the
/// caller of `ctx` to read `uri`.
pub(crate) async fn may_read(ctx: &Context, uri: &str) -> bool {
    let stack = ctx.server().read().middleware.clone();
    let params = ReadResourceRequestParams::new(uri);
    for entry in stack.list.iter() {
        if entry
            .middleware
            .check_resource_access(&params, ctx)
            .await
            .is_err()
        {
            return false;
        }
    }
    true
}

impl Default for Stack {
    fn default() -> Self {
        Self { list: Arc::new([]) }
    }
}

impl fmt::Debug for Stack {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_list()
            .entries(self.list.iter().map(|entry| entry.name))
            .finish()
    }
}

impl Stack {
    fn add(&mut self, entry: Entry) {
        self.list = self.list.iter().cloned().chain([entry]).collect();
    }

    pub(crate) fn get(&self, position: usize) -> Option<&Arc<dyn DynMiddleware>> {
        self.list.get(position).map(|entry| &entry.middleware)
    }

    /// The checks of every `AuthMiddleware` in the stack.
    pub(crate) fn auth_checks(&self) -> Vec<crate::auth::AuthChecks> {
        let layers = self.auth_layers().into_iter();
        layers.map(|auth| auth.checks().clone()).collect()
    }

    /// Every `AuthMiddleware` in the stack, in order.
    pub(crate) fn auth_layers(&self) -> Vec<Arc<crate::auth::AuthMiddleware>> {
        let layers = self.list.iter().filter_map(|entry| entry.auth.clone());
        layers.collect()
    }

    /// Every `ToolInjectionMiddleware` in the stack, in order.
    pub(crate) fn injectors(&self) -> Vec<Arc<ToolInjectionMiddleware>> {
        let injectors = self.list.iter().filter_map(|entry| entry.injector.clone());
        injectors.collect()
    }

    /// The checks of each `AuthMiddleware` after the middleware at `me`, in
    /// order, or none when `me` is not in the stack.
    pub(crate) fn auth_after(&self, me: *const ()) -> Vec<crate::auth::AuthChecks> {
        let position = self.list.iter().position(|entry| {
            let entry = Arc::as_ptr(&entry.middleware).cast::<()>();
            std::ptr::eq(entry, me)
        });
        let after = position.map_or(&[][..], |position| &self.list[position + 1..]);
        let after = after.iter().filter_map(|entry| entry.auth.as_ref());
        after.map(|auth| auth.checks().clone()).collect()
    }
}

impl FastMCP {
    /// Adds a middleware after those already registered, so that it runs
    /// inside them.  A middleware added while the server serves applies to
    /// the requests that start after it.
    #[must_use]
    pub fn middleware(self, middleware: impl Middleware) -> Self {
        let name = type_name(&middleware);
        let middleware = Arc::new(middleware);
        // The typed handles share the entry's allocation, so an
        // `AuthMiddleware` finds itself in the stack by address.
        let any: Arc<dyn std::any::Any + Send + Sync> = middleware.clone();
        let entry = Entry {
            name,
            auth: any.clone().downcast().ok(),
            cache: any.is::<ResponseCachingMiddleware>(),
            injector: any.downcast().ok(),
            middleware,
        };
        self.handle().update(Changed::NONE, |components| {
            components.middleware.add(entry);
        });
        self
    }
}

fn type_name<T>(_: &T) -> &'static str {
    std::any::type_name::<T>()
}
