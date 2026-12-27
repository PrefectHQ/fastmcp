//! [`Transformed`]: a provider with transforms of its own, Python
//! `FastMCP`'s `Provider.add_transform`.

use std::sync::Arc;

use futures::FutureExt;

use super::{
    DynTransform, Kind, PromptKind, ResourceKind, Served, TemplateKind, ToolKind, Transform,
    Transforms,
    chain::{self, Base, Next},
};
use crate::{
    Context,
    auth::{Access, AuthChecks},
    extension::StartError,
    middleware::RequestError,
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
    providers::Provider,
    tools::{TaskConfig, serve::layers_allow},
};

/// A [`Provider`] whose components pass through transforms of their own
/// before the server sees them, as a provider's `add_transform` does in
/// Python `FastMCP`.
///
/// The transforms apply before the namespace that
/// [`FastMCP::add_provider`](crate::FastMCP::add_provider) gives the
/// provider, so they see the names the provider gives.  To transform what
/// a mounted server serves, add the transforms to that server.
///
/// ```
/// use fastmcp::{providers::Namespace, transforms::Transformed};
/// # struct Catalog;
/// # impl fastmcp::providers::Provider for Catalog {}
///
/// let provider = Transformed::new(Catalog).with(Namespace::new("v1"));
/// let server = fastmcp::FastMCP::new("gateway").add_provider(provider, None);
/// # drop(server);
/// ```
pub struct Transformed<P> {
    provider: Arc<P>,
    transforms: Transforms,
}

impl<P> std::fmt::Debug for Transformed<P> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Transformed")
            .field("provider", &std::any::type_name::<P>())
            .field("transforms", &self.transforms)
            .finish()
    }
}

impl<P: Provider> Transformed<P> {
    /// `provider` with no transforms yet.
    pub fn new(provider: P) -> Self {
        Self {
            provider: Arc::new(provider),
            transforms: Transforms::default(),
        }
    }

    /// The provider with `transform` after its other transforms.
    #[must_use]
    pub fn with(mut self, transform: impl Transform) -> Self {
        self.transforms.push(transform);
        self
    }

    fn transforms(&self) -> &[Arc<dyn DynTransform>] {
        self.transforms.list()
    }

    /// The provider's items of one kind, as its transforms list them.
    async fn listed<K: Kind>(
        &self,
        items: Result<Vec<K::Definition>, RequestError>,
        ctx: &Context,
        served: impl Fn(K::Definition) -> Served<K>,
    ) -> Result<Vec<K::Definition>, RequestError> {
        let items = items?.into_iter().map(served).collect();
        let items = chain::listed(self.transforms(), items, ctx).await?;
        Ok(super::server::admitted(items, &Access::of(ctx)))
    }

    /// The tool the provider's transforms serve as `name`.
    async fn tool(
        &self,
        name: &str,
        ctx: &Context,
    ) -> Result<Option<Served<ToolKind>>, RequestError> {
        let provider = Arc::clone(&self.provider);
        let base: Arc<Base<ToolKind>> = Arc::new(move |name: String, ctx: Context| {
            let provider = Arc::clone(&provider);
            async move {
                let found = provider.get_tool(&name, &ctx).await?;
                let access = Access::of(&ctx);
                Ok(found
                    .filter(|tool| layers_allow(ctx.server(), &access, tool))
                    .map(|tool| tool_of(&provider, tool)))
            }
            .boxed()
        });
        let found = Next::new(self.transforms(), &*base).get(name, ctx).await?;
        Ok(found
            .filter(|item| item.allowed(&Access::of(ctx)))
            .inspect(super::checks::record))
    }

    async fn task_for(&self, tool: &Served<ToolKind>, ctx: &Context) -> Option<TaskConfig> {
        match &tool.origin {
            super::served::Origin::Below(name) => self.provider.tool_task_config(name, ctx).await,
            super::served::Origin::Transform(task) => Some(*task),
        }
    }

    /// The fixed resource the provider's transforms serve at `uri`.
    async fn resource(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<Served<ResourceKind>>, RequestError> {
        let provider = Arc::clone(&self.provider);
        let base: Arc<Base<ResourceKind>> = Arc::new(move |uri: String, ctx: Context| {
            let provider = Arc::clone(&provider);
            async move {
                let found = provider.get_resource(&uri, &ctx).await?;
                Ok(found.map(|resource| resource_of(&provider, resource)))
            }
            .boxed()
        });
        Next::new(self.transforms(), &*base).get(uri, ctx).await
    }

    /// The resource template the provider's transforms serve at `uri`.
    async fn template(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<Served<TemplateKind>>, RequestError> {
        let provider = Arc::clone(&self.provider);
        let base: Arc<Base<TemplateKind>> = Arc::new(move |uri: String, ctx: Context| {
            let provider = Arc::clone(&provider);
            async move {
                let found = provider.get_resource_template(&uri, &ctx).await?;
                Ok(found.map(|template| template_of(&provider, template)))
            }
            .boxed()
        });
        Next::new(self.transforms(), &*base).get(uri, ctx).await
    }

    /// The prompt the provider's transforms serve as `name`.
    async fn prompt(
        &self,
        name: &str,
        ctx: &Context,
    ) -> Result<Option<Served<PromptKind>>, RequestError> {
        let provider = Arc::clone(&self.provider);
        let base: Arc<Base<PromptKind>> = Arc::new(move |name: String, ctx: Context| {
            let provider = Arc::clone(&provider);
            async move {
                let found = provider.get_prompt(&name, &ctx).await?;
                Ok(found.map(|prompt| prompt_of(&provider, prompt)))
            }
            .boxed()
        });
        Next::new(self.transforms(), &*base).get(name, ctx).await
    }
}

/// The provider's tool `tool`, called through the provider.
fn tool_of<P: Provider>(provider: &Arc<P>, tool: Tool) -> Served<ToolKind> {
    let provider = Arc::clone(provider);
    let name = tool.name.to_string();
    let call = move |params: CallToolRequestParams, ctx| {
        let provider = Arc::clone(&provider);
        async move {
            let unknown = crate::tools::registry::unknown(&params.name);
            provider.call_tool(params, ctx).await?.ok_or(unknown.into())
        }
        .boxed()
    };
    Served::below(tool, AuthChecks::default(), &name, Arc::new(call)).called_as(&name)
}

/// The provider's fixed resource `resource`, read through the provider.
fn resource_of<P: Provider>(provider: &Arc<P>, resource: Resource) -> Served<ResourceKind> {
    let uri = resource.uri.clone();
    Served::below(resource, AuthChecks::default(), &uri, reader(provider)).called_as(&uri)
}

/// The provider's template `template`, read through the provider.
fn template_of<P: Provider>(provider: &Arc<P>, template: ResourceTemplate) -> Served<TemplateKind> {
    let uri = template.uri_template.clone();
    // A read reaches a template at the URI it asks for, which the template
    // matches, so the request keeps its URI.
    Served::below(template, AuthChecks::default(), &uri, reader(provider))
}

/// A read through the provider.
fn reader<P: Provider>(provider: &Arc<P>) -> super::served::Handler<ResourceKind> {
    let provider = Arc::clone(provider);
    Arc::new(move |params: ReadResourceRequestParams, ctx| {
        let provider = Arc::clone(&provider);
        async move {
            let unknown = crate::resources::registry::unknown(&params.uri);
            provider
                .read_resource(params, ctx)
                .await?
                .ok_or(unknown.into())
        }
        .boxed()
    })
}

/// The provider's prompt `prompt`, rendered through the provider.
fn prompt_of<P: Provider>(provider: &Arc<P>, prompt: Prompt) -> Served<PromptKind> {
    let provider = Arc::clone(provider);
    let name = prompt.name.clone();
    let render = move |params: GetPromptRequestParams, ctx| {
        let provider = Arc::clone(&provider);
        async move {
            let unknown = crate::prompts::registry::unknown(&params.name);
            provider
                .render_prompt(params, ctx)
                .await?
                .ok_or(unknown.into())
        }
        .boxed()
    };
    Served::below(prompt, AuthChecks::default(), &name, Arc::new(render)).called_as(&name)
}

impl<P: Provider> Provider for Transformed<P> {
    fn registered(&self, server: &crate::ServerHandle, namespace: Option<&str>) {
        self.provider.registered(server, namespace);
    }

    async fn list_tools(&self, ctx: &Context) -> Result<Vec<Tool>, RequestError> {
        let mut listed = self.provider.list_tools(ctx).await?;
        let access = Access::of(ctx);
        listed.retain(|tool| layers_allow(ctx.server(), &access, tool));
        self.listed(Ok(listed), ctx, |tool| tool_of(&self.provider, tool))
            .await
    }

    async fn get_tool(&self, name: &str, ctx: &Context) -> Result<Option<Tool>, RequestError> {
        let found = self.tool(name, ctx).await?;
        Ok(found.map(|tool| tool.definition().clone()))
    }

    async fn tool_task_config(&self, name: &str, ctx: &Context) -> Option<TaskConfig> {
        let tool = self.tool(name, ctx).await.ok()??;
        self.task_for(&tool, ctx).await
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        let Some(tool) = self.tool(&params.name, &ctx).await? else {
            return Ok(None);
        };
        if ctx.task_leg
            && !self
                .task_for(&tool, &ctx)
                .await
                .is_some_and(|task| task.supports_tasks())
        {
            return Err(crate::tools::registry::unknown(&params.name).into());
        }
        tool.call(params, ctx).await.map(Some)
    }

    async fn list_resources(&self, ctx: &Context) -> Result<Vec<Resource>, RequestError> {
        let listed = self.provider.list_resources(ctx).await;
        self.listed(listed, ctx, |r| resource_of(&self.provider, r))
            .await
    }

    async fn list_resource_templates(
        &self,
        ctx: &Context,
    ) -> Result<Vec<ResourceTemplate>, RequestError> {
        let listed = self.provider.list_resource_templates(ctx).await;
        self.listed(listed, ctx, |t| template_of(&self.provider, t))
            .await
    }

    async fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<Resource>, RequestError> {
        let found = self.resource(uri, ctx).await?;
        Ok(found.map(|resource| resource.definition().clone()))
    }

    async fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<ResourceTemplate>, RequestError> {
        let found = self.template(uri, ctx).await?;
        Ok(found.map(|template| template.definition().clone()))
    }

    async fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
    ) -> Result<Option<ReadResourceResponse>, RequestError> {
        if let Some(resource) = self.resource(&params.uri, &ctx).await? {
            return resource.call(params, ctx).await.map(Some);
        }
        let Some(template) = self.template(&params.uri, &ctx).await? else {
            return Ok(None);
        };
        template.call(params, ctx).await.map(Some)
    }

    async fn list_prompts(&self, ctx: &Context) -> Result<Vec<Prompt>, RequestError> {
        let listed = self.provider.list_prompts(ctx).await;
        self.listed(listed, ctx, |p| prompt_of(&self.provider, p))
            .await
    }

    async fn get_prompt(&self, name: &str, ctx: &Context) -> Result<Option<Prompt>, RequestError> {
        let found = self.prompt(name, ctx).await?;
        Ok(found.map(|prompt| prompt.definition().clone()))
    }

    async fn render_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
    ) -> Result<Option<GetPromptResponse>, RequestError> {
        let Some(prompt) = self.prompt(&params.name, &ctx).await? else {
            return Ok(None);
        };
        prompt.call(params, ctx).await.map(Some)
    }

    fn start(&self) -> impl Future<Output = Result<(), StartError>> + Send {
        self.provider.start()
    }

    fn stop(&self) -> impl Future<Output = ()> + Send {
        self.provider.stop()
    }
}
