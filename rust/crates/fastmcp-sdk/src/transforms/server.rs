//! A server's transforms over everything it serves: the lists its terminal
//! functions answer with, and the one lookup that maps a name or URI a
//! client sends through the transforms to the component it reaches.
//!
//! Every path to a component asks this lookup when the server has
//! transforms: a call, read or get, an `AuthMiddleware`'s check, the
//! `Mcp-Param-*` header check, and [`ServerHandle::served_tool`].  The
//! layer below the transforms is the server as it answers without them,
//! its own components and then its providers', so a request that reaches a
//! component through the transforms is answered by the same code that
//! answers it on a server with none.

use std::{collections::HashSet, sync::Arc};

use futures::FutureExt;

use super::{
    Kind, PromptKind, ResourceKind, Served, ServedPrompt, ServedResource, ServedTemplate,
    ServedTool, TemplateKind, ToolKind,
    chain::{self, Base, Next},
    checks,
    served::Origin,
};
use crate::{
    Context, ServerHandle,
    auth::{Access, AuthChecks, Listing},
    middleware::RequestError,
    prompts, protocol, resources,
    resources::serve::Listed,
    tools,
    versions::Entry,
};

/// A mounted child also packages its checks for a parent's transforms,
/// even if the child has no transforms of its own.
pub(crate) fn transformed(server: &ServerHandle) -> bool {
    let components = server.read();
    components.visibility.active()
        || crate::sessions::active(server)
        || !components.transforms.is_empty()
        || checks::collecting()
}

/// `items` with the components `access`'s caller may not use as the
/// transforms leave them, and every component after the first of its name
/// or URI, left out.
pub(super) fn admitted<K: Kind>(items: Vec<Served<K>>, access: &Access) -> Vec<K::Definition> {
    let mut seen = HashSet::new();
    let admitted = items.into_iter().filter(|item| item.allowed(access));
    let fresh = admitted.filter(|item| {
        let definition = item.definition();
        seen.insert((
            K::identity(definition).to_owned(),
            K::component(definition).version().map(str::to_owned),
        ))
    });
    fresh
        .inspect(checks::record)
        .map(|item| item.definition().clone())
        .collect()
}

/// Apply an allowlist to served names after every transform and namespace.
fn served_list<K: Kind>(
    ctx: &Context,
    mut items: Vec<Served<K>>,
    access: &Access,
) -> Vec<K::Definition>
where
    K::Definition: Entry,
{
    let rules = ctx.listing_visibility();
    items.retain(|item| rules.allows(K::component(item.definition())));
    crate::versions::advertised(admitted(items, access))
}

/// The component the server's transforms serve as `target`, when the
/// component's own checks let `access`'s caller use it as they leave it,
/// or with no caller, whatever its checks.
async fn found<K: Kind>(
    server: &ServerHandle,
    ctx: &Context,
    target: &str,
    access: Option<&Access>,
    base: &Base<K>,
) -> Result<Option<Served<K>>, RequestError> {
    let transforms = server.transforms();
    let found = Next::new(transforms.list(), base).get(target, ctx).await?;
    let rules = server.visibility();
    Ok(found
        .filter(|item| rules.allows(K::component(item.definition())))
        .filter(|served| access.is_none_or(|access| served.allowed(access)))
        .inspect(checks::record)
        .map(|served| served.checked(target)))
}

/// Reconstruct a registered definition at event time before running the
/// transforms. An add and remove can both precede the listener waking up.
fn registrations<K: Kind>(
    ctx: &Context,
    access: &Access,
    items: impl Iterator<Item = Served<K>>,
    restore: impl FnOnce(&Listing, AuthChecks) -> Option<Served<K>>,
) -> Vec<Served<K>> {
    let mut items: Vec<_> = items.collect();
    if let Some((guarded, include)) = ctx.listing_registration() {
        let component = guarded.listing.component();
        // A lower version still changes the versions metadata of the
        // winner. Compare this registration without the winner masking it.
        let (kind, _, address) = component.identity();
        items.retain(|item| {
            let (other, _, registered) = K::component(item.definition()).identity();
            kind != other || address != registered
        });
        if include
            && access.allows(&guarded.auth, component)
            && let Some(item) = restore(&guarded.listing, guarded.auth.clone())
        {
            items.push(item);
        }
    }
    items
}

/// The server's tools as its transforms list them.
pub(crate) async fn list_tools(ctx: &Context) -> Result<Vec<protocol::Tool>, RequestError> {
    let server = ctx.server().clone();
    let access = Access::listing(ctx);
    let (below, mut inherited) = checks::collect(ToolKind::PREFIX, tools::serve::listed(ctx)).await;
    let own = server.selected_tools(Some(&access));
    let visible = below
        .into_iter()
        .filter(|tool| tools::serve::layers_allow(&server, &access, tool));
    let items = visible.map(|tool| {
        let auth = own
            .get(&tool.name, tool.version_id())
            .map(|own| own.auth.clone());
        let auth = inherited.remove(tool.name.as_ref()).or(auth);
        tool_below(&server, tool, auth.unwrap_or_default(), None)
    });
    let items = registrations(ctx, &access, items, |item, auth| {
        let Listing::Tool(tool) = item else {
            return None;
        };
        tools::serve::layers_allow(&server, &access, tool)
            .then(|| tool_below(&server, tool.clone(), auth, None))
    });
    let items = chain::listed(server.transforms().list(), items, ctx).await?;
    Ok(served_list(ctx, items, &access))
}

/// The tool a `tools/call` of `name` reaches through `server`'s
/// transforms. A transform can remove a restricted tag or answer without
/// forwarding, so middleware must allow the source tool first. With
/// `layers`, also check the served definition. Otherwise the middleware
/// requesting this lookup checks that definition itself.
pub(crate) async fn tool(
    server: &ServerHandle,
    ctx: &Context,
    name: &str,
    access: Option<&Access>,
    layers: bool,
    resolved: Option<fn(&str)>,
) -> Result<Option<ServedTool>, RequestError> {
    let below = server.clone();
    let caller = access.cloned().map(|mut caller| {
        caller.version_target = Some(name.into());
        caller
    });
    let base: Arc<Base<ToolKind>> = Arc::new(move |name: String, ctx: Context| {
        let server = below.clone();
        let caller = caller.clone();
        async move {
            let own = server.selected_tool(&name, caller.as_ref());
            let usable = |tool: &tools::Tool| caller.as_ref().is_none_or(|a| tool.visible_to(a));
            let allowed = |tool: &protocol::Tool| {
                caller
                    .as_ref()
                    .is_none_or(|access| tools::serve::layers_allow(&server, access, tool))
            };
            if let Some(own) = own.filter(usable) {
                if !allowed(own.definition()) {
                    return Ok(None);
                }
                let auth = own.auth.clone();
                return Ok(Some(tool_below(
                    &server,
                    own.definition().clone(),
                    auth,
                    resolved,
                )));
            }
            let (provided, mut inherited) = checks::collect(
                ToolKind::PREFIX,
                crate::providers::found_tool(&server, &name, &ctx),
            )
            .await;
            let auth = inherited.remove(&name).unwrap_or_default();
            Ok(provided
                .filter(allowed)
                .map(|tool| tool_below(&server, tool, auth, resolved)))
        }
        .boxed()
    });
    let found = found(server, ctx, name, access, &*base).await?;
    let allowed = |served: &ServedTool| {
        !layers
            || access.is_none_or(|access| {
                tools::serve::layers_allow(server, access, served.definition())
            })
    };
    Ok(found.filter(allowed))
}

/// A tool the server serves without its transforms as `definition.name`,
/// answered as a server with no transforms answers it.  Each request its
/// handler gets is retargeted at that name, so a list item that a
/// transform renamed still reaches it; a template's requests keep their
/// URI, which the template matches.
fn tool_below(
    server: &ServerHandle,
    definition: protocol::Tool,
    auth: AuthChecks,
    resolved: Option<fn(&str)>,
) -> ServedTool {
    let server = server.clone();
    let below = definition.name.clone();
    Served::below(
        definition,
        auth,
        &below,
        Arc::new(move |params, ctx| {
            let server = server.clone();
            let called = ctx.component().to_owned();
            async move { tools::serve::call_below(&server, params, ctx, Some(called), resolved).await }
                .boxed()
        }),
    )
    .called_as(&below)
}

/// The server's prompts as its transforms list them.
pub(crate) async fn list_prompts(ctx: &Context) -> Result<Vec<protocol::Prompt>, RequestError> {
    let server = ctx.server().clone();
    let access = Access::listing(ctx);
    let (below, mut inherited) =
        checks::collect(PromptKind::PREFIX, prompts::serve::listed(ctx)).await;
    let own = server.selected_prompts(Some(&access));
    let items = below.into_iter().map(|prompt| {
        let auth = own
            .get(&prompt.name, prompt.version_id())
            .map(|own| own.auth.clone());
        let auth = inherited.remove(&prompt.name).or(auth);
        prompt_below(prompt, auth.unwrap_or_default())
    });
    let items = registrations(ctx, &access, items, |item, auth| {
        let Listing::Prompt(prompt) = item else {
            return None;
        };
        Some(prompt_below(prompt.clone(), auth))
    });
    let items = chain::listed(server.transforms().list(), items, ctx).await?;
    Ok(served_list(ctx, items, &access))
}

/// The prompt a `prompts/get` of `name` reaches through the server's
/// transforms, when `access`'s caller may see it.
pub(crate) async fn prompt(
    ctx: &Context,
    name: &str,
    access: &Access,
) -> Result<Option<ServedPrompt>, RequestError> {
    let mut caller = access.clone();
    caller.version_target = Some(name.into());
    let base: Arc<Base<PromptKind>> = Arc::new(move |name: String, ctx: Context| {
        let caller = caller.clone();
        async move {
            let (found, mut inherited) = checks::collect(
                PromptKind::PREFIX,
                prompts::serve::served_below(&ctx, &caller, &name),
            )
            .await;
            let own = ctx.server().selected_prompt(&name, Some(&caller));
            let own = own.filter(|own| own.visible_to(&caller));
            let auth = inherited
                .remove(&name)
                .or_else(|| own.map(|own| own.auth))
                .unwrap_or_default();
            Ok(found.map(|prompt| prompt_below(prompt, auth)))
        }
        .boxed()
    });
    found(ctx.server(), ctx, name, Some(access), &*base).await
}

/// A prompt the server serves without its transforms, rendered as a server
/// with no transforms renders it.
fn prompt_below(definition: protocol::Prompt, auth: AuthChecks) -> ServedPrompt {
    let below = definition.name.clone();
    Served::below(
        definition,
        auth,
        &below,
        Arc::new(|params, ctx| prompts::serve::render_below(params, ctx).boxed()),
    )
    .called_as(&below)
}

/// The server's fixed resources as its transforms list them.
pub(crate) async fn list_resources(ctx: &Context) -> Result<Vec<protocol::Resource>, RequestError> {
    let server = ctx.server().clone();
    let access = Access::listing(ctx);
    let (below, mut inherited) = checks::collect(
        ResourceKind::PREFIX,
        resources::serve::listed_resources(ctx),
    )
    .await;
    let items = below.into_iter().map(|resource| {
        let auth = inherited.remove(&resource.uri).unwrap_or_else(|| {
            resources::serve::own_auth(
                &server,
                &access,
                &resource.uri,
                false,
                resource.version_id(),
            )
        });
        resource_below(resource, auth)
    });
    let items = registrations(ctx, &access, items, |item, auth| {
        let Listing::Resource(Listed::Resource(resource)) = item else {
            return None;
        };
        Some(resource_below(resource.clone(), auth))
    });
    let items = chain::listed(server.transforms().list(), items, ctx).await?;
    Ok(served_list(ctx, items, &access))
}

/// The server's resource templates as its transforms list them.
pub(crate) async fn list_resource_templates(
    ctx: &Context,
) -> Result<Vec<protocol::ResourceTemplate>, RequestError> {
    let server = ctx.server().clone();
    let access = Access::listing(ctx);
    let (below, mut inherited) = checks::collect(
        TemplateKind::PREFIX,
        resources::serve::listed_templates(ctx),
    )
    .await;
    let items = below.into_iter().map(|template| {
        let auth = inherited.remove(&template.uri_template).unwrap_or_else(|| {
            resources::serve::own_auth(
                &server,
                &access,
                &template.uri_template,
                true,
                template.version_id(),
            )
        });
        template_below(template, auth)
    });
    let items = registrations(ctx, &access, items, |item, auth| {
        let Listing::Resource(Listed::Template(template)) = item else {
            return None;
        };
        Some(template_below(template.clone(), auth))
    });
    let items = chain::listed(server.transforms().list(), items, ctx).await?;
    Ok(served_list(ctx, items, &access))
}

/// What a `resources/read` of `uri` reaches through the server's
/// transforms, when `access`'s caller may see it: the fixed resource the
/// transforms serve at `uri`, else the template.
pub(crate) async fn resource(
    ctx: &Context,
    uri: &str,
    access: &Access,
) -> Result<Option<Reached>, RequestError> {
    let mut caller = access.clone();
    caller.version_target = Some(uri.into());
    let fixed: Arc<Base<ResourceKind>> = Arc::new(move |uri: String, ctx: Context| {
        let caller = caller.clone();
        async move {
            let (found, mut inherited) = checks::collect(
                ResourceKind::PREFIX,
                resources::serve::served_below(&ctx, &caller, &uri),
            )
            .await;
            let auth = inherited.remove(&uri).unwrap_or_else(|| {
                resources::serve::own_auth(ctx.server(), &caller, &uri, false, None)
            });
            Ok(found
                .and_then(Listed::resource)
                .map(|r| resource_below(r, auth)))
        }
        .boxed()
    });
    if let Some(resource) = found(ctx.server(), ctx, uri, Some(access), &*fixed).await? {
        return Ok(Some(Reached::Resource(resource)));
    }
    let found = template(ctx, uri, access, false).await?;
    Ok(found.map(Reached::Template))
}

/// The concrete URI of a read does not identify the public template.
/// Project matching local versions through the same list transforms
/// that named them for the client, without loading any providers.
async fn template_target(
    ctx: &Context,
    source: &str,
    public: &str,
) -> Result<Option<Arc<str>>, RequestError> {
    let server = ctx.server();
    let transforms = server.transforms();
    if transforms.is_empty() || !server.visibility().active() {
        return Ok(None);
    }
    let access = Access::listing(ctx);
    let own = server.selected_resources(Some(source), Some(&access));
    let candidates: Vec<_> = own
        .iter()
        .filter(|r| r.version_id().is_some())
        .filter_map(|r| Some(template_below(r.listed().template()?, r.auth.clone())))
        .collect();
    if candidates.is_empty() {
        return Ok(None);
    }
    let items = chain::listed(transforms.list(), candidates, ctx).await?;
    let templates = items
        .into_iter()
        .map(|item| item.definition().clone())
        .collect();
    Ok(resources::serve::template_for(templates, public)
        .map(|template| template.uri_template.into()))
}

/// The resource template the server's transforms serve at `uri`, a URI it
/// matches or its URI template, when `access`'s caller may see it.
pub(crate) async fn template(
    ctx: &Context,
    uri: &str,
    access: &Access,
    completing: bool,
) -> Result<Option<ServedTemplate>, RequestError> {
    let caller = access.clone();
    let public = Arc::<str>::from(uri);
    let template: Arc<Base<TemplateKind>> = Arc::new(move |uri: String, ctx: Context| {
        let mut caller = caller.clone();
        let public = public.clone();
        async move {
            caller.version_target = template_target(&ctx, &uri, &public).await?;
            if completing {
                let candidates = ctx
                    .server()
                    .selected_resources(Some(&uri), Some(&caller))
                    .completion_candidates(&uri);
                if let Some(own) = candidates
                    .into_iter()
                    .find(|resource| resource.visible_to(&caller))
                {
                    let template = own.listed().template();
                    return Ok(template.map(|template| template_below(template, own.auth.clone())));
                }
            }
            let (found, mut inherited) = checks::collect(
                TemplateKind::PREFIX,
                resources::serve::served_below(&ctx, &caller, &uri),
            )
            .await;
            let found = found.and_then(Listed::template);
            Ok(found.map(|template| {
                let auth = inherited.remove(&template.uri_template).unwrap_or_else(|| {
                    resources::serve::own_auth(
                        ctx.server(),
                        &caller,
                        &template.uri_template,
                        true,
                        template.version_id(),
                    )
                });
                template_below(template, auth)
            }))
        }
        .boxed()
    });
    found(ctx.server(), ctx, uri, Some(access), &*template).await
}

/// What a read reaches through the transforms.
pub(crate) enum Reached {
    Resource(ServedResource),
    Template(ServedTemplate),
}

impl Reached {
    /// The resource or template as the transforms list it.
    pub(crate) fn listed(&self) -> Listed {
        match self {
            Self::Resource(resource) => Listed::Resource(resource.definition().clone()),
            Self::Template(template) => Listed::Template(template.definition().clone()),
        }
    }

    /// Reads `params` from what the read reaches.
    pub(crate) async fn read(
        self,
        params: protocol::ReadResourceRequestParams,
        ctx: Context,
    ) -> Result<protocol::ReadResourceResponse, RequestError> {
        match self {
            Self::Resource(resource) => resource.call(params, ctx).await,
            Self::Template(template) => template.call(params, ctx).await,
        }
    }
}

/// A fixed resource the server serves without its transforms, read as a
/// server with no transforms reads it.
fn resource_below(definition: protocol::Resource, auth: AuthChecks) -> ServedResource {
    let below = definition.uri.clone();
    Served::below(
        definition,
        auth,
        &below,
        Arc::new(|params, ctx| resources::serve::read_below(params, ctx).boxed()),
    )
    .called_as(&below)
}

/// A resource template the server serves without its transforms, read as
/// a server with no transforms reads the URI a request gives.
fn template_below(definition: protocol::ResourceTemplate, auth: AuthChecks) -> ServedTemplate {
    let below = definition.uri_template.clone();
    Served::below(
        definition,
        auth,
        &below,
        Arc::new(|params, ctx| resources::serve::read_below(params, ctx).boxed()),
    )
}

impl ServerHandle {
    /// The tool that a `tools/call` of `name` reaches through the server's
    /// [transforms](crate::transforms), with the name it has below them
    /// ([`Served::name_before_transforms`]), or `None` when the server
    /// serves no such tool to the caller of `ctx`.  On a server with no
    /// transforms, it is the server's own tool or its first provider's.
    ///
    /// A tool the caller may not use, by its own checks or by the server's
    /// `AuthMiddleware`, is `None`, under every name a transform gives it.
    /// An extension that keys its settings by tool name finds the setting
    /// of a renamed tool through this.
    ///
    /// # Errors
    ///
    /// Returns the error of a transform that failed or panicked.
    pub async fn served_tool(
        &self,
        name: &str,
        ctx: &Context,
    ) -> Result<Option<ServedTool>, RequestError> {
        let mut access = Access::current(ctx).unwrap_or_else(|| Access::of(ctx));
        // When a parent polls a task on a mount, the task's pin belongs to
        // the child lookup. The live caller only carries the polling request.
        access.task_version.clone_from(&ctx.task_version);
        let scope = crate::sessions::Scope::lookup(self, ctx).await?;
        scope
            .run(tool(self, ctx, name, Some(&access), true, None))
            .await
    }
}

impl ServedTool {
    /// A rename keeps the original tool's task policy. A tool a transform
    /// creates has its own policy even when it shadows a registered task.
    pub(crate) async fn task_config(
        &self,
        server: &ServerHandle,
        ctx: &Context,
    ) -> Option<tools::TaskConfig> {
        match &self.origin {
            Origin::Below(name) => server.find_below(name, ctx).await.map(|tool| tool.task),
            Origin::Transform(task) => Some(*task),
        }
    }
}
