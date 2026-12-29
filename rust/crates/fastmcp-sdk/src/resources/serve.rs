//! Answering `resources/list`, `resources/templates/list`, and
//! `resources/read`.

use super::Resource;
use crate::{
    Context, ProtocolError, ServerHandle,
    auth::{Access, AuthChecks, Component, Guarded, Listing},
    context::Incoming,
    middleware::RequestError,
    protocol::{
        self, ListResourceTemplatesResult, ListResourcesResult, PaginatedRequestParams,
        ReadResourceRequestParams, ReadResourceResponse,
    },
    server::{
        Options,
        dispatch::Operation,
        pagination::{hints, page, paged},
    },
    skills,
    transforms::server as transforms,
};

/// A `resources/list` request.
pub(crate) struct ListResources(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListResources {
    type Output = ListResourcesResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("resources/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListResourcesResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListResourcesResult, ProtocolError> {
        paged!(
            ListResourcesResult,
            page(output.resources, |resource| &resource.uri, cursor, options)
        )
    }

    /// The resources, then the providers' and each skill's files, in the order
    /// they were added.  A resource at a skill
    /// file's URI is never read, so only the skill's file is listed.
    async fn answer(self, ctx: Context) -> Result<ListResourcesResult, RequestError> {
        let resources = if transforms::transformed(ctx.server()) {
            transforms::list_resources(&ctx).await?
        } else {
            listed_resources(&ctx).await
        };
        Ok(ListResourcesResult::with_all_items(resources))
    }
}

/// The fixed resources the caller of `ctx` may see, as the server lists
/// them without its transforms.
pub(crate) async fn listed_resources(ctx: &Context) -> Vec<protocol::Resource> {
    let catalog = skills::request_catalog(ctx).await;
    let access = Access::listing(ctx);
    let listed = listed(ctx.server(), &access);
    let mut resources: Vec<_> = listed.into_iter().filter_map(Listed::resource).collect();
    resources.retain(|resource| !catalog.serves(&resource.uri));
    let skills = (
        ctx.server().read().skills.providers_before(),
        catalog.resources(),
    );
    crate::providers::list_resources(ctx, resources, skills).await
}

/// A `resources/templates/list` request.
pub(crate) struct ListResourceTemplates(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListResourceTemplates {
    type Output = ListResourceTemplatesResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("resources/templates/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListResourceTemplatesResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListResourceTemplatesResult, ProtocolError> {
        paged!(
            ListResourceTemplatesResult,
            page(
                output.resource_templates,
                |template| &template.uri_template,
                cursor,
                options
            )
        )
    }

    async fn answer(self, ctx: Context) -> Result<ListResourceTemplatesResult, RequestError> {
        let templates = if transforms::transformed(ctx.server()) {
            transforms::list_resource_templates(&ctx).await?
        } else {
            listed_templates(&ctx).await
        };
        Ok(ListResourceTemplatesResult::with_all_items(templates))
    }
}

/// The resource templates the caller of `ctx` may see, as the server lists
/// them without its transforms.
pub(crate) async fn listed_templates(ctx: &Context) -> Vec<protocol::ResourceTemplate> {
    let access = Access::listing(ctx);
    let templates = listed(ctx.server(), &access);
    let templates = templates.into_iter().filter_map(Listed::template).collect();
    crate::providers::list_resource_templates(ctx, templates).await
}

/// A `resources/read` request.
pub(crate) struct ReadResource(pub(crate) ReadResourceRequestParams);

impl Operation for ReadResource {
    type Output = ReadResourceResponse;

    fn incoming(&self) -> Incoming<'_> {
        let request = Incoming::method("resources/read").on(&self.0.uri, None);
        request.answering(self.0.input_responses.clone(), self.0.request_state.clone())
    }

    /// A skill's file or manifest, else the first resource that serves the
    /// URI.  When a skill source failed and nothing serves a `skill://` URI,
    /// the read fails with the source's error, since the file may be in
    /// what failed.
    async fn answer(self, ctx: Context) -> Result<ReadResourceResponse, RequestError> {
        let hints = hints(&ctx.server().read().options);
        let result = if transforms::transformed(ctx.server()) {
            let found = transforms::resource(&ctx, &self.0.uri, &Access::of(&ctx)).await?;
            match found {
                Some(reached) => reached.read(self.0, ctx).await,
                None => Err(super::registry::unknown(&self.0.uri).into()),
            }
        } else {
            read_below(self.0, ctx).await
        };
        // Only a finished read carries cache hints; a request for input is
        // not cacheable.  A hint that the resource or its handler set stays,
        // as Python FastMCP keeps each field a handler set.
        result.map(|response| match response {
            ReadResourceResponse::Complete(mut result) => {
                result.ttl_ms = result.ttl_ms.or(hints.0);
                result.cache_scope = result.cache_scope.or(hints.1);
                ReadResourceResponse::Complete(result)
            }
            other => other,
        })
    }
}

/// Reads the URI `params` names as a server with no transforms does: a
/// skill's file or manifest, else the first resource that serves the URI.
/// When a skill source failed and nothing serves a `skill://` URI, the
/// read fails with the source's error, since the file may be in what
/// failed.
pub(crate) async fn read_below(
    params: ReadResourceRequestParams,
    ctx: Context,
) -> Result<ReadResourceResponse, RequestError> {
    let catalog = if params.uri.starts_with("skill://") {
        Some(skills::request_catalog(&ctx).await)
    } else {
        None
    };
    let skill = catalog
        .as_ref()
        .and_then(|catalog| catalog.read(&params.uri));
    let registry = ctx
        .server()
        .selected_resources(Some(&params.uri), Some(&Access::of(&ctx)));
    // Checks run user code, so they run on the copy, outside the lock.
    let access = Access::of(&ctx);
    let found = registry.find(&params.uri, |r| r.visible_to(&access));
    match (skill, found) {
        (Some(result), _) => Ok(ReadResourceResponse::Complete(result)),
        (None, Ok((resource, matched))) => {
            if !ctx
                .server()
                .permits_dispatch(&ctx.dispatch, resource.listed().component())
            {
                return Err(super::registry::unknown(ctx.dispatch.name(&params.uri)).into());
            }
            let kind = if resource.template.is_some() {
                "resource_template"
            } else {
                "resource"
            };
            crate::telemetry::local_component(kind, &resource.uri);
            resource.read(&params.uri, matched, ctx).await
        }
        (None, Err(error)) => {
            let unserved = catalog.and_then(|catalog| catalog.failure(&ctx));
            crate::providers::read_resource(params, ctx, unserved.unwrap_or(error)).await
        }
    }
}

/// A resource or template as clients list it.
#[derive(Clone, Debug)]
pub(crate) enum Listed {
    Resource(protocol::Resource),
    Template(protocol::ResourceTemplate),
}

impl Listed {
    pub(crate) fn component(&self) -> Component<'_> {
        match self {
            Self::Resource(resource) => Component::Resource(resource),
            Self::Template(template) => Component::ResourceTemplate(template),
        }
    }

    pub(crate) fn resource(self) -> Option<protocol::Resource> {
        match self {
            Self::Resource(resource) => Some(resource),
            Self::Template(_) => None,
        }
    }

    pub(crate) fn template(self) -> Option<protocol::ResourceTemplate> {
        match self {
            Self::Template(template) => Some(template),
            Self::Resource(_) => None,
        }
    }
}

/// The resources and templates that the caller of `access` may see.  The
/// checks run user code, so they run on a copy of the registry, outside
/// its lock.
fn listed(server: &ServerHandle, access: &Access) -> Vec<Listed> {
    let registry = server.selected_resources(None, Some(access));
    let visible = registry.iter().filter(|r| r.visible_to(access));
    visible.map(Resource::listed).collect()
}

/// [`answering`], else the resource or template at `uri` that the first of
/// the server's providers whose lookup finds one serves.
pub(crate) async fn served(ctx: &Context, access: &Access, uri: &str) -> Option<Listed> {
    if transforms::transformed(ctx.server()) {
        // A transform that fails decides nothing, so nothing is found.
        let found = transforms::resource(ctx, uri, access).await;
        return found.ok().flatten().map(|reached| reached.listed());
    }
    served_below(ctx, access, uri).await
}

/// What a read of `uri` reaches on a server with no transforms: a skill's
/// file, else [`answering`], else the resource or template at `uri` that
/// the first of the server's providers whose lookup finds one serves.
pub(crate) async fn served_below(ctx: &Context, access: &Access, uri: &str) -> Option<Listed> {
    if uri.starts_with("skill://") {
        let catalog = skills::request_catalog(ctx).await;
        if let Some(file) = catalog.resource(uri).filter(|file| file.uri == uri) {
            return Some(Listed::Resource(file));
        }
    }
    match answering(ctx.server(), access, uri) {
        Some(listed) => Some(listed),
        None => crate::providers::found_resource(ctx.server(), uri, ctx).await,
    }
}

/// The auth checks of the server's own resource at `key`, or its template
/// whose URI template is `key`, or none.
pub(crate) fn own_auth(
    server: &ServerHandle,
    access: &Access,
    key: &str,
    template: bool,
    version: Option<&str>,
) -> AuthChecks {
    use crate::versions::Entry;
    let registry = server.selected_resources(Some(key), Some(access));
    let mut own = registry.iter().filter(|r| {
        r.template.is_some() == template && version.is_none_or(|v| r.version_id() == Some(v))
    });
    let found = own.find(|r| match r.listed() {
        Listed::Resource(resource) => resource.uri == key,
        Listed::Template(template) => template.uri_template == key,
    });
    found.map_or_default(|r| r.auth.clone())
}

/// The resource or template that answers a read of `uri` for the caller of
/// `access`: the fixed resource at it, else the first template that
/// matches it, of those the caller may see.
pub(crate) fn answering(server: &ServerHandle, access: &Access, uri: &str) -> Option<Listed> {
    let registry = server.selected_resources(Some(uri), Some(access));
    let found = registry.find(uri, |r| r.visible_to(access)).ok();
    found.map(|(resource, _)| resource.listed())
}

/// The fixed resource at `uri`, when `caller` may see it, or with no
/// caller, whatever its checks.
pub(crate) fn fixed_at(
    server: &ServerHandle,
    caller: Option<&Access>,
    uri: &str,
) -> Option<protocol::Resource> {
    let registry = server.selected_resources(Some(uri), caller);
    let mut fixed = registry
        .iter()
        .filter(|r| r.template.is_none() && r.uri == uri);
    let found = fixed.find(|r| caller.is_none_or(|access| r.visible_to(access)));
    found.map(Resource::definition)
}

/// The first template that serves `uri`, in registration order, of those
/// `caller` may see, or with no caller, of all of them.
pub(crate) fn template_serving(
    server: &ServerHandle,
    caller: Option<&Access>,
    uri: &str,
) -> Option<protocol::ResourceTemplate> {
    let registry = server.selected_resources(Some(uri), caller);
    let mut templates = registry.iter().filter(|r| r.template.is_some());
    let visible = |r: &&Resource| caller.is_none_or(|access| r.visible_to(access));
    let found = templates.find(|r| visible(r) && r.params(uri).is_some());
    found.map(Resource::template_definition)
}

/// Whether a registered resource or template answers a read of `uri` for
/// some caller.
pub(crate) fn registered(server: &ServerHandle, uri: &str) -> bool {
    server.read().resources.find(uri, |_| true).is_ok()
}

impl Resource {
    /// The resource or template as clients list it, with its checks, for
    /// deciding who hears that it changed.
    pub(crate) fn guarded(&self) -> Guarded {
        Guarded::new(Listing::Resource(self.listed()), self.auth.clone())
    }

    /// The resource or template as clients list it.
    pub(crate) fn listed(&self) -> Listed {
        match self.template {
            Some(_) => Listed::Template(self.template_definition()),
            None => Listed::Resource(self.definition()),
        }
    }

    /// Whether the resource's own checks let the caller of `access` see it.
    pub(crate) fn visible_to(&self, access: &Access) -> bool {
        if self.auth.is_empty() || !access.checked() {
            return true;
        }
        access.allows(&self.auth, self.listed().component())
    }
}

/// The first of `templates` whose URI template is `uri`, as a completion
/// names it, or else the first that serves `uri`, as Python looks a
/// template up.
pub(crate) fn template_for(
    templates: Vec<protocol::ResourceTemplate>,
    uri: &str,
) -> Option<protocol::ResourceTemplate> {
    let named = templates
        .iter()
        .position(|template| template.uri_template == uri);
    let found = named.or_else(|| templates.iter().position(|template| serves(template, uri)));
    found.and_then(|index| templates.into_iter().nth(index))
}

/// Whether `template` serves `uri`.
fn serves(template: &protocol::ResourceTemplate, uri: &str) -> bool {
    let parsed = super::template::Template::parse(&template.uri_template)
        .ok()
        .flatten();
    parsed.is_some_and(|parsed| parsed.params(&template.uri_template, uri, &[]).is_some())
}
