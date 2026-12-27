//! Answering `tools/list` and `tools/call`.

use std::borrow::Cow;

use serde_json::Value;

use super::{TaskConfig, Tool};
use crate::{
    Context, ProtocolError, ServerHandle,
    auth::{Access, Component, Guarded, Listing},
    context::Incoming,
    elicitation::drive,
    extension::ToolCallNext,
    middleware::{InjectedCall, RequestError},
    protocol::{
        self, CallToolRequestParams, CallToolResponse, JsonObject, ListToolsResult,
        PaginatedRequestParams,
    },
    server::{
        Options,
        dispatch::Operation,
        pagination::{page, paged},
    },
    transforms::server as transforms,
};

/// A `tools/list` request.
pub(crate) struct ListTools(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListTools {
    type Output = ListToolsResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("tools/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListToolsResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListToolsResult, ProtocolError> {
        paged!(
            ListToolsResult,
            page(output.tools, |tool| &tool.name, cursor, options)
        )
    }

    async fn answer(self, ctx: Context) -> Result<ListToolsResult, RequestError> {
        let tools = if transforms::transformed(ctx.server()) {
            transforms::list_tools(&ctx).await?
        } else {
            listed(&ctx).await
        };
        Ok(ListToolsResult::with_all_items(tools))
    }
}

/// The tools the caller of `ctx` may see, as the server lists them without
/// its transforms: its own, then its providers'.
pub(crate) async fn listed(ctx: &Context) -> Vec<protocol::Tool> {
    // Checks run user code, so they run on a copy, outside the lock.
    let access = Access::listing(ctx);
    let registry = ctx.server().selected_tools(Some(&access));
    let visible = registry.iter().filter(|tool| tool.visible_to(&access));
    let tools = visible.map(|tool| tool.definition().clone()).collect();
    crate::providers::list_tools(ctx, tools).await
}

/// A `tools/call` request.
pub(crate) struct CallTool(pub(crate) CallToolRequestParams);

impl Operation for CallTool {
    type Output = CallToolResponse;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("tools/call").on(&self.0.name, self.0.arguments.as_ref())
    }

    /// Runs the extensions' interceptors, the first registered outermost,
    /// and then the tool.  A tool the caller may not see answers as an
    /// unknown one, and no interceptor stands in for it.  The tool can be
    /// replaced while the interceptors run, so
    /// [`ServerHandle::call_tool`] checks the one it runs again.
    async fn answer(self, ctx: Context) -> Result<CallToolResponse, RequestError> {
        let access = Access::of(&ctx);
        let hidden = if let Some(tool) = injected(&ctx, &self.0.name) {
            !tool.visible_to(&access)
        } else if transforms::transformed(ctx.server()) {
            let found =
                transforms::tool(ctx.server(), &ctx, &self.0.name, Some(&access), false, None);
            found.await?.is_none()
        } else {
            let registered = ctx.server().selected_tool(&self.0.name, Some(&access));
            registered.is_some_and(|tool| !tool.visible_to(&access))
        };
        if hidden {
            return Err(super::registry::unknown(&self.0.name).into());
        }
        let next = ToolCallNext::first(&ctx.server().extensions());
        next.run(self.0, ctx).await
    }
}

/// Lookups in the interceptor chain must see the same handler as
/// dispatch. An injected tool shadows a registered task of the same name.
fn injected(ctx: &Context, name: &str) -> Option<Tool> {
    ctx.get::<InjectedCall>()
        .map(|call| call.0)
        .filter(|tool| tool.name() == name)
}

impl Context {
    pub(crate) fn matches_task_version(&self, tool: &protocol::Tool) -> bool {
        self.task_version
            .as_ref()
            .is_none_or(|pin| pin.0.as_deref() == Component::Tool(tool).version())
    }
}

impl ServerHandle {
    /// Runs a tool the way a `tools/call` ends: looks `params.name` up in
    /// the live registry, through the server's
    /// [transforms](crate::transforms) when it has any, and runs the tool's
    /// handler with `params`'s arguments, ending the round with an
    /// input-required result when the handler asks for input.  No middleware or interceptor of this
    /// server runs.  A tool this server serves through a mounted server
    /// runs that server's middleware and interceptors, as every request
    /// for a mounted component does.
    ///
    /// Inside a request, the tool runs only when the request's caller
    /// passes its [auth checks](crate::auth) and every `AuthMiddleware`'s,
    /// checked on the copy that runs; otherwise it answers as an unknown
    /// tool.  Outside any request, such as in a task the handler spawned,
    /// no check runs.
    ///
    /// `ctx` becomes the context of this call, with its arguments and input
    /// answers from `params`.  A background task runs each round of a tool
    /// through here with a [detached](Context::detached) context.
    ///
    /// # Errors
    ///
    /// Returns the tool's failure as the tool returned it, before the
    /// server turns it into a result with `isError: true`; an
    /// invalid-params error (-32602) for a tool the server does not have;
    /// and the call's own protocol errors, such as a `requestState` that
    /// does not open.
    pub fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> impl Future<Output = Result<CallToolResponse, RequestError>> + Send + '_ {
        // A prompt can call its own synthetic tool. Box the dispatch
        // future before polling it so the nesting check can stop the cycle.
        Box::pin(self.in_process(async move {
            let scope = crate::sessions::Scope::nested(self, &ctx).await?;
            scope.run(self.run_tool(params, ctx, None)).await
        }))
    }

    /// The terminal call. Only the request's interceptor chain supplies a
    /// span hook, so a direct in-process call cannot relabel its caller.
    pub(crate) async fn run_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        resolved: Option<fn(&str)>,
    ) -> Result<CallToolResponse, RequestError> {
        if injected(&ctx, &params.name).is_some() || !transforms::transformed(self) {
            return call_below(self, params, ctx, None, resolved).await;
        }
        let access = Access::current(&ctx);
        let served =
            transforms::tool(self, &ctx, &params.name, access.as_ref(), true, resolved).await?;
        let Some(tool) = served.filter(|tool| ctx.matches_task_version(tool.definition())) else {
            return Err(super::registry::unknown(&params.name).into());
        };
        // A transform may replace the whole handler without forwarding.
        // Check its source before entering user code and again at dispatch.
        if ctx.task_leg
            && !tool
                .task_config(self, &ctx)
                .await
                .is_some_and(|task| task.supports_tasks())
        {
            return Err(super::registry::unknown(&params.name).into());
        }
        // The tool runs under the name the client called, so a panic or a
        // masked error names the tool the client knows.
        let mut called =
            ctx.for_call(Incoming::method(Cow::Borrowed("tools/call")).on(&params.name, None));
        called.task_leg = ctx.task_leg;
        tool.call(params, called).await
    }
}

/// A tool as a `tools/call` by the context's caller would reach it, which
/// [`ServerHandle::find_tool`] returns.
#[derive(Clone, Debug)]
#[non_exhaustive]
pub struct FoundTool {
    /// The tool's definition, under the name the call used.
    pub definition: protocol::Tool,
    /// How the tool's calls run as background tasks.
    pub task: TaskConfig,
}

impl FoundTool {
    /// What is wrong with `arguments` for the tool's input schema, in the
    /// words of the error a call with them would get, or `None` when the
    /// check finds nothing.  It checks types, enums, bounds, required
    /// arguments, and arguments a closed schema does not name, so a call
    /// it passes can still fail to deserialize.
    pub fn argument_problem(&self, arguments: Option<&JsonObject>) -> Option<String> {
        let arguments = Value::Object(arguments.cloned().unwrap_or_default());
        super::args::mismatch(&arguments, &self.definition.input_schema)
            .map(|reason| format!("invalid arguments: {reason}"))
    }
}

impl ServerHandle {
    /// The tool that a `tools/call` of `name` from `ctx`'s caller would
    /// run. An injected tool takes precedence over the server's own tool.
    /// A local tool hidden by its checks or by `AuthMiddleware`
    /// answers as an unknown tool. If no
    /// local tool matches, the first matching provider serves the call,
    /// through mounted servers, namespaces, and renames.  `None` is what
    /// the call would answer as an unknown tool.
    ///
    /// The tasks extension reads it before it makes a task, so that a
    /// hidden tool answers a task call as an unknown one does.
    pub async fn find_tool(&self, name: &str, ctx: &Context) -> Option<FoundTool> {
        let scope = crate::sessions::Scope::lookup(self, ctx).await.ok()?;
        scope.run(self.find_in_scope(name, ctx)).await
    }

    async fn find_in_scope(&self, name: &str, ctx: &Context) -> Option<FoundTool> {
        let found = if let Some(tool) = injected(ctx, name) {
            tool.runnable_by(self, &Access::of(ctx)).then(|| FoundTool {
                definition: tool.definition().clone(),
                task: tool.task_config(),
            })
        } else if transforms::transformed(self) {
            let access = Access::of(ctx);
            let served = transforms::tool(self, ctx, name, Some(&access), true, None)
                .await
                .ok()??;
            Some(FoundTool {
                definition: served.definition().clone(),
                task: served.task_config(self, ctx).await?,
            })
        } else {
            self.find_below(name, ctx).await
        };
        found.filter(|tool| ctx.matches_task_version(&tool.definition))
    }

    /// Resolves the tool before server transforms, including the task
    /// configuration of the first provider that serves the name.
    pub(crate) async fn find_below(&self, name: &str, ctx: &Context) -> Option<FoundTool> {
        let access = Access::of(ctx);
        let own = self.selected_tool(name, Some(&access));
        if let Some(tool) = own {
            return tool.runnable_by(self, &access).then(|| FoundTool {
                definition: tool.definition().clone(),
                task: tool.task_config(),
            });
        }
        crate::providers::found_with_task(self, &access, name, ctx).await
    }

    /// Answers a `tools/call` with `ctx`, a [detached](Context::detached)
    /// context, as the server answers a client's call after its middleware
    /// and interceptors: it runs [`call_tool`](Self::call_tool) as the
    /// context's caller, so the tool's checks and every `AuthMiddleware`'s
    /// apply to the snapshot's access token, and a tool's failure becomes
    /// a result with `isError: true`, its text hidden when the server
    /// masks error details.
    ///
    /// Each round checks that the tool still allows task execution.
    /// A replacement that only allows direct calls answers as unknown.
    ///
    /// # Errors
    ///
    /// Returns the call's protocol error, such as an unknown tool's.
    pub async fn answer_task_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<CallToolResponse, ProtocolError> {
        let name = params.name.clone();
        let request = Incoming::method(Cow::Borrowed("tools/call")).on(&name, None);
        let mut ctx = ctx.for_call(request);
        ctx.task_leg = true;
        let caller = Access::of(&ctx);
        // The tasks extension cancels and drains its worker in stop().
        // Counting a worker here would wait for it before it can be cancelled.
        let call = self.with_call(self.call_tool(params, ctx.clone()));
        let outcome = crate::auth::with_caller(caller, call).await;
        outcome.or_else(|error| error.into_tool_response(&ctx))
    }
}

/// Calls the tool `params` names as a server with no transforms does: its
/// own tool when the caller may run it, else its first provider's.
///
/// The tool's context names it `called`, the name the client called it
/// by, when a transform renamed it.
pub(crate) async fn call_below(
    server: &ServerHandle,
    params: CallToolRequestParams,
    ctx: Context,
    called: Option<String>,
    resolved: Option<fn(&str)>,
) -> Result<CallToolResponse, RequestError> {
    let injected = injected(&ctx, &params.name);
    let from_registry = injected.is_none();
    let access = Access::current(&ctx);
    let tool = injected.or_else(|| server.selected_tool(&params.name, access.as_ref()));
    let runnable = |tool: &Tool| access.as_ref().is_none_or(|a| tool.runnable_by(server, a));
    let Some(tool) = tool else {
        return crate::providers::call_tool(server, params, ctx).await;
    };
    // The task can spend time queued or waiting for input. Check the
    // same copy that runs, even if a mount or middleware changed it.
    if !server.permits_dispatch(&ctx.dispatch, Component::Tool(tool.definition()))
        || (ctx.task_leg && !tool.task_config().supports_tasks())
    {
        return Err(super::registry::unknown(ctx.dispatch.name(&params.name)).into());
    }
    if !runnable(&tool) {
        if ctx.task_leg {
            return Err(super::registry::unknown(&params.name).into());
        }
        return crate::providers::call_tool(server, params, ctx).await;
    }
    if from_registry && let Some(resolved) = resolved {
        resolved(tool.name());
    }
    run_as(tool, params, ctx, called).await
}

/// Runs `tool`'s handler with `params`'s arguments, ending the round with
/// an input-required result when the handler asks for input.
pub(crate) async fn run(
    tool: Tool,
    params: CallToolRequestParams,
    ctx: Context,
) -> Result<CallToolResponse, RequestError> {
    run_as(tool, params, ctx, None).await
}

/// [`run`], with the tool's context naming it `called` when it is given.
async fn run_as(
    tool: Tool,
    params: CallToolRequestParams,
    ctx: Context,
    called: Option<String>,
) -> Result<CallToolResponse, RequestError> {
    let arguments = params.arguments.unwrap_or_default();
    let name = called.as_deref().unwrap_or(&params.name);
    let request = Incoming::method(Cow::Borrowed("tools/call"))
        .on(name, Some(&arguments))
        .answering(params.input_responses, params.request_state);
    let ctx = ctx.for_call(request);
    drive(&ctx, |ctx| tool.call(&ctx, arguments.clone())).await
}

/// The definition of the tool named `name`, when the caller of `access`
/// may run it: its own checks and every `AuthMiddleware`'s allow it.
pub(crate) fn runnable(
    server: &ServerHandle,
    access: &Access,
    name: &str,
) -> Option<protocol::Tool> {
    let tool = server.selected_tool(name, Some(access));
    let tool = tool.filter(|tool| tool.runnable_by(server, access));
    tool.map(|tool| tool.definition().clone())
}

/// [`visible`], else the definition of the tool named `name` that the
/// first of the server's providers whose lookup finds one serves.
pub(crate) async fn served(ctx: &Context, access: &Access, name: &str) -> Option<protocol::Tool> {
    if transforms::transformed(ctx.server()) {
        // A transform that fails decides nothing, so the tool is not found.
        let found = transforms::tool(ctx.server(), ctx, name, Some(access), false, None).await;
        return found.ok().flatten().map(|tool| tool.definition().clone());
    }
    match visible(ctx.server(), access, name) {
        Some(tool) => Some(tool),
        None => crate::providers::found_tool(ctx.server(), name, ctx).await,
    }
}

/// Whether every `AuthMiddleware` on `server` lets the caller of `access`
/// run `tool`, a tool of its own or of a provider.  The checks run user
/// code, so the caller must not hold the registry's lock.
pub(crate) fn layers_allow(server: &ServerHandle, access: &Access, tool: &protocol::Tool) -> bool {
    let layers = server.read().middleware.auth_checks();
    let component = Component::Tool(tool);
    layers.iter().all(|checks| access.allows(checks, component))
}

/// The definition of the tool named `name`, when the caller of `access`
/// may see it.
pub(crate) fn visible(
    server: &ServerHandle,
    access: &Access,
    name: &str,
) -> Option<protocol::Tool> {
    found(server, Some(access), name)
}

/// The definition of the tool named `name`, when `caller` may see it, or
/// with no caller, whatever its checks.
pub(crate) fn found(
    server: &ServerHandle,
    caller: Option<&Access>,
    name: &str,
) -> Option<protocol::Tool> {
    let tool = server.selected_tool(name, caller);
    let tool = tool.filter(|tool| caller.is_none_or(|access| tool.visible_to(access)));
    tool.map(|tool| tool.definition().clone())
}

impl Tool {
    /// The tool as clients list it, with its checks, for deciding who
    /// hears that it changed.
    pub(crate) fn guarded(&self) -> Guarded {
        Guarded::new(Listing::Tool(self.definition().clone()), self.auth.clone())
    }

    /// Whether the tool's own checks let the caller of `access` see it.
    pub(crate) fn visible_to(&self, access: &Access) -> bool {
        access.allows(&self.auth, Component::Tool(self.definition()))
    }

    /// Whether the caller of `access` may run this tool: its own checks
    /// and every `AuthMiddleware` on `server` allow it.  The checks run
    /// user code, so the caller must not hold the registry's lock.
    pub(crate) fn runnable_by(&self, server: &ServerHandle, access: &Access) -> bool {
        self.visible_to(access) && layers_allow(server, access, self.definition())
    }
}
