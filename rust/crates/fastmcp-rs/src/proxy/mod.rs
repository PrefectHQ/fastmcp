//! Serve another MCP server through a local provider.

mod changes;
mod command;
pub use command::ProxyCommand;
#[cfg(feature = "http-client")]
mod url;
#[cfg(feature = "http-client")]
pub use url::ProxyUrl;
mod forward;
mod relay;
pub(crate) use relay::Relay;
mod lists;
mod skills;
#[cfg(test)]
mod tests;

use crate::{
    Context, FastMCP, client::Client, middleware::RequestError, protocol as p, providers::Provider,
};
use lists::{Cache, List};
use std::{sync::Arc, time::Duration};

/// A backend for a proxy server.
#[derive(Debug)]
pub struct ProxyTarget(Target);

#[derive(Debug)]
enum Target {
    Connected(Arc<Client>),
    Command(Box<ProxyCommand>),
    #[cfg(feature = "http-client")]
    Url(ProxyUrl),
}

impl From<Client> for ProxyTarget {
    fn from(client: Client) -> Self {
        Self(Target::Connected(Arc::new(client)))
    }
}

/// Create a server that forwards tools, prompts, resources and resource templates.
pub fn create_proxy(target: impl Into<ProxyTarget>) -> FastMCP {
    FastMCP::new("proxy").add_provider(ProxyProvider::new(target), None)
}

/// A backend that can be mounted alongside local components or other providers.
#[derive(Clone)]
pub struct ProxyProvider {
    inner: Arc<Inner>,
    ttl: Duration,
}

impl std::fmt::Debug for ProxyProvider {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ProxyProvider")
            .field("cache_ttl", &self.ttl)
            .finish_non_exhaustive()
    }
}

#[derive(Default)]
struct Lists {
    tools: Cache<p::Tool>,
    resources: Cache<p::Resource>,
    templates: Cache<p::ResourceTemplate>,
    prompts: Cache<p::Prompt>,
    skills: Cache<p::Skill>,
    files: skills::Files,
}

struct Inner {
    target: ProxyTarget,
    lists: Arc<Lists>,
    changes: changes::Changes,
}

type Result<T> = std::result::Result<T, RequestError>;

// A deadline for all pages together keeps one stalled provider from
// holding up every other provider in a merged list.
const LIST_TIMEOUT: Duration = Duration::from_secs(30);

impl ProxyProvider {
    /// Mount an MCP backend. Component lookups reuse lists for five minutes.
    pub fn new(target: impl Into<ProxyTarget>) -> Self {
        Self {
            inner: Arc::new(Inner {
                target: target.into(),
                lists: Arc::default(),
                changes: changes::Changes::default(),
            }),
            ttl: Duration::from_secs(300),
        }
    }

    /// Set the lifetime of list entries used for lookups. Zero disables caching.
    #[must_use]
    pub fn cache_ttl(mut self, ttl: Duration) -> Self {
        self.ttl = ttl;
        self
    }

    async fn client(&self, ctx: &Context) -> Result<Arc<Client>> {
        let connect = async {
            let client = match &self.inner.target.0 {
                Target::Connected(client) => Ok(client.clone()),
                Target::Command(command) => command.connect().await,
                #[cfg(feature = "http-client")]
                Target::Url(url) => return url.connect(ctx, &self.inner).await,
            }?;
            self.inner.changes.watch(&client, &self.inner.lists).await;
            Ok(client)
        };
        tokio::select! {
            biased;
            () = ctx.cancelled() => Err(forward::failed()),
            client = connect => client,
        }
    }

    async fn list<T: List>(&self, cache: &Cache<T>, ctx: &Context) -> Result<Vec<T>> {
        cache.list(self, ctx).await
    }
}

impl Provider for ProxyProvider {
    fn registered(&self, server: &crate::ServerHandle, namespace: Option<&str>) {
        self.inner.changes.register(server, namespace);
    }

    async fn stop(&self) {
        self.inner.changes.stop().await;
        if let Target::Command(command) = &self.inner.target.0 {
            command.stop().await;
        }
    }

    async fn list_tools(&self, ctx: &Context) -> Result<Vec<p::Tool>> {
        self.list(&self.inner.lists.tools, ctx).await
    }

    async fn list_resources(&self, ctx: &Context) -> Result<Vec<p::Resource>> {
        self.list(&self.inner.lists.resources, ctx).await
    }

    async fn list_resource_templates(&self, ctx: &Context) -> Result<Vec<p::ResourceTemplate>> {
        self.list(&self.inner.lists.templates, ctx).await
    }

    async fn list_prompts(&self, ctx: &Context) -> Result<Vec<p::Prompt>> {
        self.list(&self.inner.lists.prompts, ctx).await
    }

    async fn call_tool(
        &self,
        mut params: p::CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<p::CallToolResponse>> {
        params.meta = None;
        params.request_state = forward::open(&ctx)?;
        let request = p::ClientRequest::CallToolRequest(p::CallToolRequest::new(params));
        let client = self.client(&ctx).await?;
        forward::call(&ctx, forward::send(&client, &ctx, request).await?).map(Some)
    }

    async fn read_resource(
        &self,
        mut params: p::ReadResourceRequestParams,
        ctx: Context,
    ) -> Result<Option<p::ReadResourceResponse>> {
        params.meta = None;
        params.request_state = forward::open(&ctx)?;
        let request = p::ClientRequest::ReadResourceRequest(p::ReadResourceRequest::new(params));
        let client = self.client(&ctx).await?;
        forward::read(&ctx, forward::send(&client, &ctx, request).await?).map(Some)
    }

    async fn render_prompt(
        &self,
        mut params: p::GetPromptRequestParams,
        ctx: Context,
    ) -> Result<Option<p::GetPromptResponse>> {
        params.meta = None;
        params.request_state = forward::open(&ctx)?;
        let request = p::ClientRequest::GetPromptRequest(p::GetPromptRequest::new(params));
        let client = self.client(&ctx).await?;
        forward::render(&ctx, forward::send(&client, &ctx, request).await?).map(Some)
    }
}
