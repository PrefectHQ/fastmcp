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
        // Checks run user code, so they run on a copy, outside the lock.
        let registry = ctx.server().read().tools.clone();
        let access = Access::of(&ctx);
        let visible = registry.iter().filter(|tool| tool.visible_to(&access));
        let tools = visible.map(|tool| tool.definition().clone()).collect();
        let tools = crate::providers::list_tools(&ctx, tools).await;
        Ok(ListToolsResult::with_all_items(tools))
    }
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
        let selected = injected(&ctx, &self.0.name)
            .or_else(|| ctx.server().read().tools.get(&self.0.name).cloned());
        let hidden = selected.is_some_and(|tool| !tool.visible_to(&Access::of(&ctx)));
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

impl ServerHandle {
    /// Runs a tool the way a `tools/call` ends: looks `params.name` up in
    /// the live registry and runs the tool's handler with `params`'s
    /// arguments, ending the round with an input-required result when the
    /// handler asks for input.  No middleware or interceptor of this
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
    pub async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<CallToolResponse, RequestError> {
        self.run_tool(params, ctx, |_| {}).await
    }

    /// The terminal call. Only the request's interceptor chain supplies a
    /// span hook, so a direct in-process call cannot relabel its caller.
    pub(crate) async fn run_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        resolved: fn(&str),
    ) -> Result<CallToolResponse, RequestError> {
        let injected = injected(&ctx, &params.name);
        let from_registry = injected.is_none();
        let tool = injected.or_else(|| self.read().tools.get(&params.name).cloned());
        let caller = crate::auth::current_caller();
        let runnable = |tool: &Tool| caller.as_ref().is_none_or(|a| tool.runnable_by(self, a));
        let Some(tool) = tool else {
            return crate::providers::call_tool(self, params, ctx).await;
        };
        // The task can spend time queued or waiting for input. Check the
        // same copy that runs, even if a mount or middleware changed it.
        if ctx.task_leg && !tool.task_config().supports_tasks() {
            return Err(super::registry::unknown(&params.name).into());
        }
        if !runnable(&tool) {
            if ctx.task_leg {
                return Err(super::registry::unknown(&params.name).into());
            }
            return crate::providers::call_tool(self, params, ctx).await;
        }
        if from_registry {
            resolved(tool.name());
        }
        let arguments = params.arguments.unwrap_or_default();
        let request = Incoming::method(Cow::Borrowed("tools/call"))
            .on(&params.name, Some(&arguments))
            .answering(params.input_responses, params.request_state);
        let ctx = ctx.for_call(request);
        drive(&ctx, |ctx| tool.call(&ctx, arguments.clone())).await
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
        let access = Access::of(ctx);
        let own = injected(ctx, name).or_else(|| self.read().tools.get(name).cloned());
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
        let outcome = crate::auth::with_caller(caller, self.call_tool(params, ctx.clone())).await;
        outcome.or_else(|error| error.into_tool_response(&ctx))
    }
}

/// The definition of the tool named `name`, when the caller of `access`
/// may run it: its own checks and every `AuthMiddleware`'s allow it.
pub(crate) fn runnable(
    server: &ServerHandle,
    access: &Access,
    name: &str,
) -> Option<protocol::Tool> {
    let tool = server.read().tools.get(name).cloned();
    let tool = tool.filter(|tool| tool.runnable_by(server, access));
    tool.map(|tool| tool.definition().clone())
}

/// [`visible`], else the definition of the tool named `name` that the
/// first of the server's providers whose lookup finds one serves.
pub(crate) async fn served(ctx: &Context, access: &Access, name: &str) -> Option<protocol::Tool> {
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
    let tool = server.read().tools.get(name).cloned();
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
