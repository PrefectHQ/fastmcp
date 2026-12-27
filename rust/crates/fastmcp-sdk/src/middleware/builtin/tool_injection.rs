//! [`ToolInjectionMiddleware`].

use std::sync::Arc;

use crate::{
    Context, ProtocolError,
    middleware::{Middleware, Next, RequestError},
    protocol::{
        self, CallToolRequestParams, CallToolResponse, ErrorCode, ErrorData, TASKS_EXTENSION_ID,
    },
    tools::{TaskMode, Tool},
};

/// What an [`InjectedTool`]'s guard says about a caller.
#[derive(Debug)]
pub enum Access {
    /// The caller sees the tool and may call it.
    Allowed,
    /// The caller does not see the tool and cannot call it.  The server
    /// answers as if the middleware did not provide it, so a registered tool
    /// of the same name stays.
    Hidden,
    /// The caller sees that the name is taken but may not call it: the tool
    /// is not listed, the registered tool of the same name is not listed
    /// either, and a call fails with this error.  A refused injected tool
    /// shadows the registered one, so a caller cannot reach the registered
    /// tool by being refused the injected one.
    Refused(RequestError),
}

type Guard = Arc<dyn Fn(&Context) -> Access + Send + Sync>;

/// A [`Tool`] that [`ToolInjectionMiddleware`] lists and calls, with an
/// optional guard that decides who may use it.
#[derive(Clone)]
pub struct InjectedTool {
    tool: Tool,
    guard: Option<Guard>,
}

impl std::fmt::Debug for InjectedTool {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("InjectedTool")
            .field("tool", &self.tool.name())
            .finish_non_exhaustive()
    }
}

impl From<Tool> for InjectedTool {
    fn from(tool: Tool) -> Self {
        Self { tool, guard: None }
    }
}

impl InjectedTool {
    /// Decides, for each request, whether the caller may see and call the
    /// tool.  Without a guard every caller may.
    #[must_use]
    pub fn guard(mut self, guard: impl Fn(&Context) -> Access + Send + Sync + 'static) -> Self {
        self.guard = Some(Arc::new(guard));
        self
    }

    /// What the tool's own checks, its guard, and the server's
    /// `AuthMiddleware` say about the caller of `ctx`, in that order: the
    /// first that does not allow the caller decides.
    fn access(&self, ctx: &Context, rules: &crate::visibility::Rules) -> Access {
        let checked = crate::auth::injected_access(ctx, &self.tool, rules);
        if matches!(checked, Access::Hidden) {
            return checked;
        }
        match self
            .guard
            .as_ref()
            .map_or(Access::Allowed, |guard| guard(ctx))
        {
            Access::Allowed => checked,
            verdict => verdict,
        }
    }
}

/// Lists tools that no component of the server provides, and calls them
/// when a client asks.  It is Python `FastMCP`'s `ToolInjectionMiddleware`.
///
/// An injected tool takes a registered tool's place in the list when they
/// share a name, and answers calls to that name, unless its guard hides it
/// from the caller.  When several injecting middleware provide a name, the
/// one added first wins.  When two tools given to one middleware share a
/// name, the last wins.
///
/// The call goes down the chain as any `tools/call` does, and the server
/// runs the injected tool where it would run a registered one.  So the
/// middleware added after this one, and the server's extensions, see the
/// call and its errors, and a timeout or rate limit applies to it.
/// [`ServerHandle::get_tool`](crate::ServerHandle::get_tool) finds the
/// injected definition even in middleware added before this one. During
/// a request, the lookup evaluates the [guard](InjectedTool::guard) in
/// that request's context. Outside a request it skips the guard.
///
/// An injected tool passes the auth checks a registered one does: its own
/// [`auth`](Tool::auth) checks hide it, as a guard's [`Access::Hidden`]
/// does, and an [`AuthMiddleware`](crate::auth::AuthMiddleware) that
/// denies it refuses it, as [`Access::Refused`] does, wherever that
/// middleware sits.
///
/// An injected tool cannot run as a background task, because the task runs
/// in a context that has no injected tool.
#[derive(Clone, Debug)]
pub struct ToolInjectionMiddleware {
    tools: Vec<InjectedTool>,
}

impl ToolInjectionMiddleware {
    /// A middleware that injects `tools`.
    pub fn new<T: Into<InjectedTool>>(tools: impl IntoIterator<Item = T>) -> Self {
        let mut injected: Vec<InjectedTool> = Vec::new();
        for tool in tools.into_iter().map(Into::into) {
            match injected
                .iter_mut()
                .find(|known| known.tool.name() == tool.tool.name())
            {
                Some(known) => *known = tool,
                None => injected.push(tool),
            }
        }
        Self { tools: injected }
    }

    /// The definitions of the injected tools, one for each name, in the
    /// order the names were first given.
    pub fn tools(&self) -> Vec<protocol::Tool> {
        self.tools
            .iter()
            .map(|injected| injected.tool.definition().clone())
            .collect()
    }

    /// The definition of the injected tool with this name.
    pub fn tool(&self, name: &str) -> Option<protocol::Tool> {
        self.find(name)
            .map(|injected| injected.tool.definition().clone())
    }

    /// The injected tool named `name`, when the caller of `ctx` sees it,
    /// whether or not it may call it.
    pub(crate) fn serving(&self, ctx: &Context, name: &str) -> Option<Tool> {
        let injected = self.find(name)?;
        let seen = !matches!(
            injected.access(ctx, &ctx.server().visibility()),
            Access::Hidden
        );
        seen.then(|| injected.tool.clone())
    }

    /// A hidden injection leaves the next definition available. A refusal
    /// shadows it, even though neither definition can be returned.
    pub(crate) fn lookup(
        &self,
        name: &str,
        ctx: Option<&Context>,
    ) -> Option<Result<protocol::Tool, RequestError>> {
        let injected = self.find(name)?;
        let access = ctx.map_or(Access::Allowed, |ctx| {
            injected.access(ctx, &ctx.server().visibility())
        });
        match access {
            Access::Allowed => Some(Ok(injected.tool.definition().clone())),
            Access::Refused(error) => Some(Err(error)),
            Access::Hidden => None,
        }
    }

    fn find(&self, name: &str) -> Option<&InjectedTool> {
        self.tools
            .iter()
            .find(|injected| injected.tool.name() == name)
    }
}

impl Middleware for ToolInjectionMiddleware {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Tool>>,
    ) -> Result<Vec<protocol::Tool>, RequestError> {
        let mut listed = next.run((), ctx.clone()).await?;
        let mut added = Vec::new();
        let rules = ctx.listing_visibility();
        for injected in &self.tools {
            let allowed = match injected.access(&ctx, &rules) {
                Access::Hidden => continue,
                Access::Allowed => true,
                Access::Refused(_) => false,
            };
            let name = injected.tool.name();
            listed.retain(|tool| tool.name != name);
            if allowed {
                added.push(injected.tool.definition().clone());
            }
        }
        listed.extend(added);
        Ok(listed)
    }

    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let Some(injected) = self.find(&params.name) else {
            return next.run(params, ctx).await;
        };
        match injected.access(&ctx, &ctx.server().visibility()) {
            Access::Hidden => return next.run(params, ctx).await,
            Access::Refused(error) => return Err(error),
            Access::Allowed => {}
        }
        // An outer injecting middleware that allowed the name has already
        // set the tool, and it wins.
        if ctx
            .get::<InjectedCall>()
            .is_none_or(|set| set.0.name() != params.name)
        {
            check_task(&ctx, &injected.tool)?;
            ctx.insert(InjectedCall(injected.tool.clone()));
        }
        next.run(params, ctx).await
    }
}

/// The detached worker cannot recover a request's injected handler.
/// A mounted server may also inject a tool while handling a queued leg.
fn check_task(ctx: &Context, tool: &Tool) -> Result<(), ProtocolError> {
    let task = tool.task_config();
    let declared = ctx.client_supports_extension(TASKS_EXTENSION_ID);
    if ctx.task_leg || (task.supports_tasks() && declared) {
        return Err(ProtocolError::invalid_params(
            "An injected tool cannot run as a background task.",
        ));
    }
    if task.mode() == TaskMode::Required {
        let message = format!(
            "Tool '{}' requires the tasks extension ({TASKS_EXTENSION_ID}); the client did not declare it for this request.",
            tool.name()
        );
        let data =
            serde_json::json!({"requiredCapabilities":{"extensions":{TASKS_EXTENSION_ID:{}}}});
        return Err(ErrorData::new(
            ErrorCode::MISSING_REQUIRED_CLIENT_CAPABILITY,
            message,
            Some(data),
        )
        .into());
    }
    Ok(())
}

/// The injected tool that answers the current `tools/call`, which
/// [`ServerHandle::call_tool`](crate::ServerHandle::call_tool) runs in place
/// of a registered tool of the same name.  It is stored in the request's
/// values, so middleware added after the injecting one, and the server's
/// extensions, handle the call as they handle any other.
#[derive(Clone)]
pub(crate) struct InjectedCall(pub(crate) Tool);
