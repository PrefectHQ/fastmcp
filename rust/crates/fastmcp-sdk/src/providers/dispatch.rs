//! How a server's terminal functions ask its providers, after its own
//! registry: lists merge in provider order and keep the first item of each
//! key, and a call, read, or get goes to the first provider that serves it.

use std::{borrow::Cow, collections::HashSet};

use futures::future::join_all;

use super::{Answer, DynProvider, Entry};
use crate::{
    Context, ProtocolError, ServerHandle,
    auth::{Access, Component},
    context::Incoming,
    middleware::RequestError,
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
    resources::serve::Listed,
    tools::FoundTool,
    transforms::checks,
};

/// A provider's list method, as a function the merge can call on each.
type List<T> = for<'a> fn(&'a dyn DynProvider, &'a Context) -> Answer<'a, Vec<T>>;

/// `own`, then each provider's items whose key no earlier item has.  The
/// providers list at once, so a slow one delays the list by its own time
/// only.  A provider whose list fails is logged and left out.
async fn merged<T: crate::versions::Entry>(
    ctx: &Context,
    own: Vec<T>,
    key: fn(&T) -> &str,
    list: List<T>,
) -> Vec<T> {
    merged_with(ctx, own, key, list, (0, Vec::new())).await
}

/// [`merged`], with `extra` items listed after the first `extra.0`
/// providers' and before the others', where the server's skills sit.
async fn merged_with<T: crate::versions::Entry>(
    ctx: &Context,
    own: Vec<T>,
    key: fn(&T) -> &str,
    list: List<T>,
    extra: (usize, Vec<T>),
) -> Vec<T> {
    let providers = ctx.server().providers();
    if providers.is_empty() {
        return own.into_iter().chain(extra.1).collect();
    }
    let (position, mut extra) = (extra.0, Some(extra.1));
    let lists = providers
        .list()
        .iter()
        .map(|entry| checks::provider(list(&*entry.provider, ctx)));
    let lists = join_all(lists).await;
    let mut items = own;
    let mut seen: HashSet<String> = items.iter().map(|item| key(item).to_owned()).collect();
    for (index, (entry, (listed, mut inherited))) in providers.list().iter().zip(lists).enumerate()
    {
        if index == position {
            keep_new(&mut items, &mut seen, key, extra.take());
        }
        match listed {
            Ok(listed) => {
                let start = items.len();
                let listed = crate::versions::provider_list(ctx, listed);
                // A provider can contribute several versions of one name.
                // Only a later provider's definitions lose the name.
                let mut contributed = HashSet::new();
                items.extend(listed.into_iter().filter(|item| {
                    !seen.contains(key(item))
                        && contributed
                            .insert((key(item).to_owned(), item.version_id().map(str::to_owned)))
                }));
                for item in &items[start..] {
                    let id = key(item);
                    seen.insert(id.to_owned());
                    if let Some(auth) = inherited.remove(id) {
                        checks::remember(id, auth);
                    }
                }
            }
            Err(error) => {
                tracing::warn!(provider = entry.name(), %error, "a provider failed to list, so its components are left out");
            }
        }
    }
    keep_new(&mut items, &mut seen, key, extra);
    items
}

/// Adds the items of `listed` whose key `seen` has not.
fn keep_new<T>(
    items: &mut Vec<T>,
    seen: &mut HashSet<String>,
    key: fn(&T) -> &str,
    listed: Option<Vec<T>>,
) {
    let fresh = listed.into_iter().flatten();
    items.extend(fresh.filter(|item| seen.insert(key(item).to_owned())));
}

/// The server's own tools, then each provider's.
pub(crate) async fn list_tools(ctx: &Context, own: Vec<Tool>) -> Vec<Tool> {
    merged(ctx, own, |tool| &tool.name, |p, ctx| p.list_tools(ctx)).await
}

/// The server's own resources, then each provider's, with the server's
/// skill files, `skills.1`, after the first `skills.0` providers.
pub(crate) async fn list_resources(
    ctx: &Context,
    own: Vec<Resource>,
    skills: (usize, Vec<Resource>),
) -> Vec<Resource> {
    merged_with(
        ctx,
        own,
        |resource| &resource.uri,
        |p, ctx| p.list_resources(ctx),
        skills,
    )
    .await
}

/// The server's own resource templates, then each provider's.
pub(crate) async fn list_resource_templates(
    ctx: &Context,
    own: Vec<ResourceTemplate>,
) -> Vec<ResourceTemplate> {
    let key: fn(&ResourceTemplate) -> &str = |template| &template.uri_template;
    merged(ctx, own, key, |p, ctx| p.list_resource_templates(ctx)).await
}

/// The server's own prompts, then each provider's.
pub(crate) async fn list_prompts(ctx: &Context, own: Vec<Prompt>) -> Vec<Prompt> {
    merged(
        ctx,
        own,
        |prompt| &prompt.name,
        |p, ctx| p.list_prompts(ctx),
    )
    .await
}

/// Calls a tool that `server` does not have itself on the first provider
/// whose lookup finds one by that name.  Over HTTP, rmcp has already
/// checked the call's `Mcp-Param-*` headers against that definition (see
/// `headers.rs`).
pub(crate) async fn call_tool(
    server: &ServerHandle,
    params: CallToolRequestParams,
    ctx: Context,
) -> Result<CallToolResponse, RequestError> {
    let request = Incoming::method(Cow::Borrowed("tools/call"))
        .on(&params.name, params.arguments.as_ref())
        .answering(params.input_responses.clone(), params.request_state.clone());
    let mut delegated = ctx.for_call(request);
    delegated.dispatch = ctx.dispatch.clone();
    delegated.task_leg = ctx.task_leg;
    let ctx = delegated;
    let unknown = || {
        ProtocolError::invalid_params(format!("unknown tool: {}", ctx.dispatch.name(&params.name)))
    };
    let caller = crate::auth::current_caller();
    for entry in server.providers().list() {
        let Some(tool) = looked_up(entry, &params.name, &ctx).await else {
            continue;
        };
        // The first provider's tool is the one the caller asked for, so one
        // that the server's `AuthMiddleware` denies answers as an unknown
        // tool does, as the server's own hidden tool does.
        let allowed = |access| crate::tools::serve::layers_allow(server, access, &tool);
        if !server.permits_dispatch(&ctx.dispatch, Component::Tool(&tool))
            || !caller.as_ref().is_none_or(allowed)
        {
            return Err(unknown().into());
        }
        // A provider can replace a removed local tool, or take over
        // after another provider declines the call. It must opt in itself.
        if ctx.task_leg
            && !entry
                .provider
                .tool_task_config(&params.name, &ctx)
                .await
                .is_some_and(|task| task.supports_tasks())
        {
            return Err(unknown().into());
        }
        if let Some(response) = entry
            .provider
            .call_tool(params.clone(), ctx.clone())
            .await?
        {
            return Ok(response);
        }
    }
    Err(unknown().into())
}

/// The definition of the tool `name` that the first of `server`'s
/// providers whose lookup finds one serves.
pub(crate) async fn found_tool(server: &ServerHandle, name: &str, ctx: &Context) -> Option<Tool> {
    for entry in server.providers().list() {
        if let Some(tool) = looked_up(entry, name, ctx).await {
            return Some(tool);
        }
    }
    None
}

/// The tool `name` that a call reaches through `server`'s providers, as
/// [`call_tool`] routes it, with the task configuration its provider
/// gives it, or `None` when the call would answer as an unknown tool.
pub(crate) async fn found_with_task(
    server: &ServerHandle,
    access: &Access,
    name: &str,
    ctx: &Context,
) -> Option<FoundTool> {
    for entry in server.providers().list() {
        let Some(definition) = looked_up(entry, name, ctx).await else {
            continue;
        };
        if !crate::tools::serve::layers_allow(server, access, &definition) {
            return None;
        }
        let task = entry.provider.tool_task_config(name, ctx).await?;
        return Some(FoundTool { definition, task });
    }
    None
}

/// The prompt `name` that the first of `server`'s providers whose lookup
/// finds one serves.
pub(crate) async fn found_prompt(
    server: &ServerHandle,
    name: &str,
    ctx: &Context,
) -> Option<Prompt> {
    for entry in server.providers().list() {
        if let Some(prompt) = prompt_of(entry, name, ctx).await {
            return Some(prompt);
        }
    }
    None
}

/// The resource or template at `uri` that the first of `server`'s
/// providers whose lookup finds one serves.
pub(crate) async fn found_resource(
    server: &ServerHandle,
    uri: &str,
    ctx: &Context,
) -> Option<Listed> {
    for entry in server.providers().list() {
        if let Some(listed) = resource_of(entry, uri, ctx).await {
            return Some(listed);
        }
    }
    None
}

/// `entry`'s prompt `name`, with a failed lookup logged and treated as
/// none.
async fn prompt_of(entry: &Entry, name: &str, ctx: &Context) -> Option<Prompt> {
    let found = entry.provider.get_prompt(name, ctx).await;
    skipped(entry, name, found.as_ref().err());
    found.ok().flatten()
}

/// `entry`'s fixed resource at `uri`, else its first template that serves
/// `uri`, with a failed lookup logged and treated as none.
async fn resource_of(entry: &Entry, uri: &str, ctx: &Context) -> Option<Listed> {
    let fixed = entry.provider.get_resource(uri, ctx).await;
    skipped(entry, uri, fixed.as_ref().err());
    if let Some(resource) = fixed.ok().flatten() {
        return Some(Listed::Resource(resource));
    }
    let template = entry.provider.get_resource_template(uri, ctx).await;
    skipped(entry, uri, template.as_ref().err());
    template.ok().flatten().map(Listed::Template)
}

/// Logs a lookup of `key` that failed with `error`, after which the server
/// asks the next provider, as Python does, so that one provider that is
/// down does not make every later provider's components unreachable while
/// the lists still show them.
fn skipped(entry: &Entry, key: &str, error: Option<&RequestError>) {
    if let Some(error) = error {
        tracing::warn!(provider = entry.name(), key, %error, "a provider failed to look up a component, so it was skipped");
    }
}

/// `entry`'s definition of the tool `name`, with a failed lookup logged
/// and treated as none.
pub(super) async fn looked_up(entry: &Entry, name: &str, ctx: &Context) -> Option<Tool> {
    let found = entry.provider.get_tool(name, ctx).await;
    skipped(entry, name, found.as_ref().err());
    // A provider may take over a name after a version is removed from the
    // registry. It must serve the task's original version to take over a leg.
    found
        .ok()
        .flatten()
        .filter(|tool| ctx.matches_task_version(tool))
}

/// Reads a URI that the server's own resources do not serve from the first
/// provider whose lookup finds a resource or template there, or fails with
/// `unserved`.
pub(crate) async fn read_resource(
    params: ReadResourceRequestParams,
    mut ctx: Context,
    unserved: ProtocolError,
) -> Result<ReadResourceResponse, RequestError> {
    for entry in ctx.server().providers().list() {
        let Some(listed) = resource_of(entry, &params.uri, &ctx).await else {
            continue;
        };
        if !ctx
            .server()
            .permits_dispatch(&ctx.dispatch, listed.component())
        {
            return Err(crate::resources::registry::unknown(ctx.dispatch.name(&params.uri)).into());
        }
        ctx.provider_template = listed.template().map(|t| t.uri_template);
        if let Some(template) = &ctx.provider_template {
            crate::telemetry::provided_template(template);
        }
        let read = entry.provider.read_resource(params, ctx).await?;
        return read.ok_or_else(|| unserved.into());
    }
    Err(unserved.into())
}

/// Renders a prompt the server does not have itself from the first
/// provider whose lookup finds one by that name, or fails with `unserved`.
pub(crate) async fn render_prompt(
    params: GetPromptRequestParams,
    ctx: Context,
    unserved: ProtocolError,
) -> Result<GetPromptResponse, RequestError> {
    for entry in ctx.server().providers().list() {
        let Some(prompt) = prompt_of(entry, &params.name, &ctx).await else {
            continue;
        };
        if !ctx
            .server()
            .permits_dispatch(&ctx.dispatch, Component::Prompt(&prompt))
        {
            return Err(crate::prompts::registry::unknown(ctx.dispatch.name(&params.name)).into());
        }
        let render = entry.provider.render_prompt(params, ctx).await?;
        return render.ok_or_else(|| unserved.into());
    }
    Err(unserved.into())
}
