//! Answering `prompts/list` and `prompts/get`.

use super::Prompt;
use crate::{
    Context, ProtocolError, ServerHandle,
    auth::{Access, Component, Guarded, Listing},
    context::Incoming,
    middleware::RequestError,
    protocol::{
        self, GetPromptRequestParams, GetPromptResponse, ListPromptsResult, PaginatedRequestParams,
    },
    server::{
        Options,
        dispatch::Operation,
        pagination::{page, paged},
    },
    transforms::server as transforms,
};

/// A `prompts/list` request.
pub(crate) struct ListPrompts(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListPrompts {
    type Output = ListPromptsResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("prompts/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListPromptsResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListPromptsResult, ProtocolError> {
        paged!(
            ListPromptsResult,
            page(output.prompts, |prompt| &prompt.name, cursor, options)
        )
    }

    async fn answer(self, ctx: Context) -> Result<ListPromptsResult, RequestError> {
        let prompts = if transforms::transformed(ctx.server()) {
            transforms::list_prompts(&ctx).await?
        } else {
            listed(&ctx).await
        };
        Ok(ListPromptsResult::with_all_items(prompts))
    }
}

/// The prompts the caller of `ctx` may see, as the server lists them
/// without its transforms: its own, then its providers'.
pub(crate) async fn listed(ctx: &Context) -> Vec<protocol::Prompt> {
    // Checks run user code, so they run on a copy, outside the lock.
    let access = Access::listing(ctx);
    let registry = ctx.server().selected_prompts(Some(&access));
    let visible = registry.iter().filter(|p| p.visible_to(&access));
    let prompts = visible.map(|prompt| prompt.definition.clone()).collect();
    crate::providers::list_prompts(ctx, prompts).await
}

/// A `prompts/get` request.
pub(crate) struct GetPrompt(pub(crate) GetPromptRequestParams);

impl Operation for GetPrompt {
    type Output = GetPromptResponse;

    fn incoming(&self) -> Incoming<'_> {
        let request = Incoming::method("prompts/get").on(&self.0.name, self.0.arguments.as_ref());
        request.answering(self.0.input_responses.clone(), self.0.request_state.clone())
    }

    async fn answer(self, ctx: Context) -> Result<GetPromptResponse, RequestError> {
        if !transforms::transformed(ctx.server()) {
            return render_below(self.0, ctx).await;
        }
        let found = transforms::prompt(&ctx, &self.0.name, &Access::of(&ctx)).await?;
        match found {
            Some(prompt) => prompt.call(self.0, ctx).await,
            None => Err(super::registry::unknown(&self.0.name).into()),
        }
    }
}

/// Renders the prompt `params` names as a server with no transforms does:
/// its own prompt when the caller may see it, else its first provider's.
pub(crate) async fn render_below(
    params: GetPromptRequestParams,
    ctx: Context,
) -> Result<GetPromptResponse, RequestError> {
    let prompt = ctx
        .server()
        .selected_prompt(&params.name, Some(&Access::of(&ctx)));
    let prompt = prompt.filter(|prompt| prompt.visible_to(&Access::of(&ctx)));
    let Some(prompt) = prompt else {
        let unknown = super::registry::unknown(&params.name);
        return crate::providers::render_prompt(params, ctx, unknown).await;
    };
    if !ctx
        .server()
        .permits_dispatch(&ctx.dispatch, Component::Prompt(prompt.definition()))
    {
        return Err(super::registry::unknown(ctx.dispatch.name(&params.name)).into());
    }
    crate::telemetry::local_component("prompt", &params.name);
    prompt.get(params.arguments, ctx).await
}

/// [`visible`], else the prompt named `name` that the first of the
/// server's providers whose lookup finds one serves.
pub(crate) async fn served(ctx: &Context, access: &Access, name: &str) -> Option<protocol::Prompt> {
    if transforms::transformed(ctx.server()) {
        // A transform that fails decides nothing, so the prompt is not found.
        let found = transforms::prompt(ctx, name, access).await;
        return found
            .ok()
            .flatten()
            .map(|prompt| prompt.definition().clone());
    }
    served_below(ctx, access, name).await
}

/// [`served`] on a server with no transforms.
pub(crate) async fn served_below(
    ctx: &Context,
    access: &Access,
    name: &str,
) -> Option<protocol::Prompt> {
    match visible(ctx.server(), access, name) {
        Some(prompt) => Some(prompt),
        None => crate::providers::found_prompt(ctx.server(), name, ctx).await,
    }
}

/// The definition of the prompt named `name`, when the caller of `access`
/// may see it.
pub(crate) fn visible(
    server: &ServerHandle,
    access: &Access,
    name: &str,
) -> Option<protocol::Prompt> {
    found(server, Some(access), name)
}

/// The definition of the prompt named `name`, when `caller` may see it,
/// or with no caller, whatever its checks.
pub(crate) fn found(
    server: &ServerHandle,
    caller: Option<&Access>,
    name: &str,
) -> Option<protocol::Prompt> {
    let prompt = server.selected_prompt(name, caller);
    let prompt = prompt.filter(|prompt| caller.is_none_or(|access| prompt.visible_to(access)));
    prompt.map(|prompt| prompt.definition)
}

impl Prompt {
    /// The prompt as clients list it, with its checks, for deciding who
    /// hears that it changed.
    pub(crate) fn guarded(&self) -> Guarded {
        Guarded::new(Listing::Prompt(self.definition.clone()), self.auth.clone())
    }

    /// The prompt as clients list it.
    pub(crate) fn definition(&self) -> &protocol::Prompt {
        &self.definition
    }

    /// Whether the prompt's own checks let the caller of `access` see it.
    pub(crate) fn visible_to(&self, access: &Access) -> bool {
        access.allows(&self.auth, Component::Prompt(&self.definition))
    }
}
