//! [`AuthMiddleware`], which applies checks to every component.

use std::collections::BTreeSet;

use futures::future::OptionFuture;

use super::{
    Access, AuthChecks, AuthContext, Component, InsufficientScopeError, Shortfall,
    run_with_shortfall, scope_requirements,
};
use crate::{
    Context, completion,
    middleware::{Middleware, Next, RequestError},
    prompts,
    protocol::{
        CallToolRequestParams, CallToolResponse, CompleteRequestParams, CompleteResult,
        GetPromptRequestParams, GetPromptResponse, Prompt, ReadResourceRequestParams, Resource,
        ResourceTemplate, Tool,
    },
    resources, skills, tools,
};

/// Middleware that applies auth checks to every tool, resource, template,
/// and prompt, as Python `FastMCP`'s `AuthMiddleware` does.
///
/// It leaves the components its checks deny out of every list, and refuses
/// a call, read, or get of one.  A refusal is a message the client sees
/// even when the server masks error details: an `isError` result for
/// `tools/call`, and an internal error (-32603) for `resources/read` and
/// `prompts/get`.  A refusal for lacking scopes, when every other check
/// allowed, is an [`InsufficientScopeError`] that names the scopes the
/// token lacks, those of the `AuthMiddleware` layers after it too, up to
/// the first layer with a check that is not about scopes.  A refusal for
/// any other reason, and a request for a component the caller cannot see
/// or the server does not serve, reads "not found or not authorized".
///
/// A completion of a denied prompt's or template's arguments answers with
/// no values.  Over stdio every check passes.
#[derive(Clone, Debug)]
pub struct AuthMiddleware {
    checks: AuthChecks,
}

impl AuthMiddleware {
    /// Middleware that requires every one of `checks`.
    pub fn new(checks: impl Into<AuthChecks>) -> Self {
        Self {
            checks: checks.into(),
        }
    }

    /// The middleware's checks, which later layers' shortfalls read.
    pub(crate) fn checks(&self) -> &AuthChecks {
        &self.checks
    }

    fn allows(&self, access: &Access, component: Component<'_>) -> bool {
        access.allows(&self.checks, component)
    }

    /// Refuses a request for `component`, a `kind` named `name`, unless the
    /// checks allow it.  `None` is a component the caller cannot see or the
    /// server does not serve.
    fn authorize(
        &self,
        ctx: &Context,
        access: &Access,
        (kind, name): (&str, &str),
        component: Option<Component<'_>>,
    ) -> Result<(), RequestError> {
        let refused = |reason: &str| {
            RequestError::new(format!(
                "Authorization failed for {kind} '{name}': {reason}"
            ))
        };
        let Some(component) = component else {
            return Err(refused("not found or not authorized"));
        };
        let auth = AuthContext::new(access.token(), component);
        let outcome = run_with_shortfall(&self.checks, &auth);
        match outcome.map_err(|denial| RequestError::new(denial.to_string()))? {
            Shortfall::Allowed => Ok(()),
            Shortfall::Denied => Err(refused("not found or not authorized")),
            Shortfall::Scopes(missing) => {
                let missing: Vec<String> = self
                    .chain_shortfall(ctx, &auth, missing)
                    .into_iter()
                    .collect();
                let reason = format!("insufficient scope (required: {})", missing.join(", "));
                let denial =
                    InsufficientScopeError::new(missing).with_message(refused(&reason).to_string());
                Err(RequestError::new(denial.to_string()))
            }
        }
    }

    /// Widens this layer's shortfall with the scopes the `AuthMiddleware`
    /// layers after it in the chain would ask for, so one
    /// re-authorization covers them all.  It reads their requirements
    /// without running them, and stops at the first layer with a check that
    /// is not about scopes: that gate's verdict is unknown, so nothing at
    /// or after it may be named.
    fn chain_shortfall(
        &self,
        ctx: &Context,
        auth: &AuthContext<'_>,
        mut missing: BTreeSet<String>,
    ) -> BTreeSet<String> {
        let me = std::ptr::from_ref(self).cast::<()>();
        let later = ctx.server().read().middleware.auth_after(me);
        for checks in later {
            let Some(scopes) = scope_requirements(&checks, auth) else {
                break;
            };
            missing.extend(scopes);
        }
        missing
    }
}

impl Middleware for AuthMiddleware {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let access = Access::of(&ctx);
        if access.checked() {
            // The call may reach a tool that an injector later in the chain
            // serves in place of the server's own.
            let injected = super::injection::reached_tool(&ctx, &params.name);
            let tool = match injected {
                Some(tool) => Some(tool.definition().clone()),
                None => tools::serve::served(&ctx, &access, &params.name).await,
            };
            let name = ("tool", &*params.name);
            self.authorize(&ctx, &access, name, tool.as_ref().map(Component::Tool))?;
        }
        next.run(params, ctx).await
    }

    async fn check_resource_access(
        &self,
        params: &ReadResourceRequestParams,
        ctx: &Context,
    ) -> Result<(), RequestError> {
        // Over stdio every check passes, so nothing is looked up.  The
        // option keeps both transports on the same lines.
        let access = Access::of(ctx);
        let read = (access.checked()).then(|| self.authorize_read(ctx, &access, &params.uri));
        OptionFuture::from(read).await.unwrap_or(Ok(()))
    }

    async fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Result<GetPromptResponse, RequestError> {
        // Over stdio every check passes, so nothing is looked up.  The
        // option keeps both transports on the same lines.
        let access = Access::of(&ctx);
        let get = (access.checked()).then(|| self.authorize_get(&ctx, &access, &params.name));
        OptionFuture::from(get).await.unwrap_or(Ok(()))?;
        next.run(params, ctx).await
    }

    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        let access = Access::of(&ctx);
        let mut tools = next.run((), ctx).await?;
        tools.retain(|tool| self.allows(&access, Component::Tool(tool)));
        Ok(tools)
    }

    async fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<Resource>>,
    ) -> Result<Vec<Resource>, RequestError> {
        let access = Access::of(&ctx);
        let mut resources = next.run((), ctx).await?;
        resources.retain(|resource| self.allows(&access, Component::Resource(resource)));
        Ok(resources)
    }

    async fn on_list_resource_templates(
        &self,
        ctx: Context,
        next: Next<(), Vec<ResourceTemplate>>,
    ) -> Result<Vec<ResourceTemplate>, RequestError> {
        let access = Access::of(&ctx);
        let mut templates = next.run((), ctx).await?;
        templates.retain(|template| self.allows(&access, Component::ResourceTemplate(template)));
        Ok(templates)
    }

    async fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<Prompt>>,
    ) -> Result<Vec<Prompt>, RequestError> {
        let access = Access::of(&ctx);
        let mut prompts = next.run((), ctx).await?;
        prompts.retain(|prompt| self.allows(&access, Component::Prompt(prompt)));
        Ok(prompts)
    }

    /// Refuses a completion for a denied prompt or template with the error
    /// the server answers for an unknown reference.
    async fn on_complete(
        &self,
        params: CompleteRequestParams,
        ctx: Context,
        next: Next<CompleteRequestParams, CompleteResult>,
    ) -> Result<CompleteResult, RequestError> {
        let access = Access::of(&ctx);
        let allows = |component: Component<'_>| self.allows(&access, component);
        completion::serve::permit(&ctx, &access, &params.r#ref, allows).await?;
        next.run(params, ctx).await
    }
}

impl AuthMiddleware {
    /// Refuses `tool`, which an injector serves, as this middleware refuses
    /// a call of a registered tool.
    pub(crate) fn authorize_tool(
        &self,
        ctx: &Context,
        access: &Access,
        tool: &tools::Tool,
    ) -> Result<(), RequestError> {
        let component = Component::Tool(tool.definition());
        let checked = access.checked();
        let refusal =
            checked.then(|| self.authorize(ctx, access, ("tool", tool.name()), Some(component)));
        refusal.unwrap_or(Ok(()))
    }

    /// Refuses a get of the prompt `name` unless the checks allow it for the
    /// caller of `access`.
    async fn authorize_get(
        &self,
        ctx: &Context,
        access: &Access,
        name: &str,
    ) -> Result<(), RequestError> {
        let prompt = prompts::serve::served(ctx, access, name).await;
        let component = prompt.as_ref().map(Component::Prompt);
        self.authorize(ctx, access, ("prompt", name), component)
    }

    /// Refuses a read of `uri` unless the checks allow the resource,
    /// template, or skill file that answers it for the caller of `access`.
    async fn authorize_read(
        &self,
        ctx: &Context,
        access: &Access,
        uri: &str,
    ) -> Result<(), RequestError> {
        let name = ("resource", uri);
        // A skill answers a skill:// URI before any resource does, so the
        // skill's file is what the checks see.  A URI the skill serves
        // under another spelling than the one it lists is refused.
        if uri.starts_with("skill://") {
            let catalog = skills::request_catalog(ctx).await;
            if catalog.serves(uri) {
                let mut listed = catalog.resources().into_iter();
                let file = listed.find(|resource| resource.uri == uri);
                return self.authorize(ctx, access, name, file.as_ref().map(Component::Resource));
            }
        }
        let found = resources::serve::served(ctx, access, uri).await;
        let component = found.as_ref().map(resources::serve::Listed::component);
        self.authorize(ctx, access, name, component)
    }
}
