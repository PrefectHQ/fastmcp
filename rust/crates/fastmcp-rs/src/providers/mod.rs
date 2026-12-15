//! Providers: components that live outside a server's own registry, the
//! port of Python `FastMCP`'s `Provider`.
//!
//! A [`Provider`] lists tools, resources, resource templates, and prompts,
//! and answers the calls, reads, and gets for them.  A server asks its
//! providers on every request, after its own components, so what a
//! provider serves can change at any time.  Add one with
//! [`FastMCP::add_provider`].
//!
//! [`FastMCP::mount`] serves another server's components through a
//! provider, with the mounted server's middleware running on each request
//! that reaches it.  A [`Namespace`] prefixes the names and URIs of a
//! provider's components, so two providers can serve components of the same
//! name side by side.
//!
//! There is no `LocalProvider` type: a server's own components are its
//! registry, which comes before every provider, and a server mounted with no
//! namespace is what Python's `LocalProvider` gives a parent.

mod dispatch;
mod duplicate;
#[cfg(feature = "http-server")]
mod headers;
mod lifespan;
mod mount;
pub(crate) mod namespace;
mod renamed;
mod skills;
#[cfg(test)]
mod tests;

use std::{fmt, sync::Arc};

use futures::{FutureExt, future::BoxFuture};

pub(crate) use self::dispatch::{
    call_tool, found_prompt, found_resource, found_tool, found_with_task, list_prompts,
    list_resource_templates, list_resources, list_tools, read_resource, render_prompt,
};
#[cfg(feature = "http-server")]
pub(crate) use self::headers::{called, called_tool};
pub use self::{duplicate::OnDuplicate, namespace::Namespace};
pub(crate) use self::{
    duplicate::{Duplicates, refused as refused_duplicates},
    lifespan::lifespan_entries,
};
use crate::{
    Context, Error, FastMCP, ServerHandle,
    extension::StartError,
    middleware::RequestError,
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
    server::changes::Changed,
    tools::TaskConfig,
};

/// Components that live outside a server's own registry, such as those of
/// a database, a remote server, or an `OpenAPI` document.
///
/// Every method has a default, for a provider that serves nothing of that
/// kind, so a provider implements only what it serves, with `async fn`.
///
/// The server asks its own registry first and then each provider in the
/// order they were added.  Lists keep the first component of each name or
/// URI.  A call, read, or get goes to the first provider whose lookup
/// ([`get_tool`](Self::get_tool), [`get_prompt`](Self::get_prompt),
/// [`get_resource`](Self::get_resource), or
/// [`get_resource_template`](Self::get_resource_template)) finds the
/// component, and an `AuthMiddleware` checks the component that lookup
/// returns.  That is the component the list shows unless a mounted
/// server's list middleware hides one, since a lookup runs no list
/// middleware, as in Python.
///
/// A list or a lookup that fails is logged and that provider is left out,
/// as in Python, so one provider that is down does not hide or block every
/// other component.
pub trait Provider: Send + Sync + 'static {
    /// Called when this provider is added. A provider that relays changes can
    /// record the mount here. It must avoid retaining the server itself,
    /// since that would keep the provider alive in a cycle.
    fn registered(&self, _server: &ServerHandle, _namespace: Option<&str>) {}

    /// Every tool the provider serves.
    fn list_tools(
        &self,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<Tool>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(Vec::new()))
    }

    /// The definition of the tool named `name`, or `None` when the provider
    /// has no such tool.  The server asks it to find the provider that
    /// serves a call, and over HTTP rmcp checks the call's `Mcp-Param-*`
    /// headers against the definition's `x-mcp-header` annotations.  The
    /// default lists the tools and finds the one named `name`.
    fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
    ) -> impl Future<Output = Result<Option<Tool>, RequestError>> + Send {
        async move {
            let tools = crate::versions::provided(ctx, self.list_tools(ctx).await?);
            Ok(tools.into_iter().find(|tool| tool.name == name))
        }
    }

    /// Calls the tool `params` names, or returns `Ok(None)` when the
    /// provider has no such tool.  A tool's failure is an error, which the
    /// server turns into a result with `isError: true`, as for its own
    /// tools.
    fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> impl Future<Output = Result<Option<CallToolResponse>, RequestError>> + Send {
        let _ = (params, ctx);
        std::future::ready(Ok(None))
    }

    /// How the calls of the tool named `name` run as background tasks,
    /// which the server's tasks extension reads after
    /// [`get_tool`](Self::get_tool) has found the tool.  The default is
    /// [`TaskConfig::forbidden`], so a provider's tools run at once unless
    /// it says otherwise.  A provider that forwards calls to another
    /// server, as a proxy does, keeps the default, because the other
    /// server runs the call.  A provider that wraps another passes the
    /// question on, or its tools run at once. Return `None` when a
    /// delegated lookup denies the caller or no longer finds the tool.
    /// A visible tool that runs only directly returns
    /// `Some(TaskConfig::forbidden())`.
    fn tool_task_config(
        &self,
        name: &str,
        ctx: &Context,
    ) -> impl Future<Output = Option<TaskConfig>> + Send {
        let _ = (name, ctx);
        std::future::ready(Some(TaskConfig::forbidden()))
    }

    /// Every fixed resource the provider serves.
    fn list_resources(
        &self,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<Resource>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(Vec::new()))
    }

    /// Every resource template the provider serves.
    fn list_resource_templates(
        &self,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<ResourceTemplate>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(Vec::new()))
    }

    /// The fixed resource at `uri`, or `None` when the provider has none
    /// there.  The server asks it, and then
    /// [`get_resource_template`](Self::get_resource_template), to find the
    /// provider that serves a read, and an `AuthMiddleware` checks what it
    /// returns.  The default lists the resources and finds the one at `uri`.
    fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> impl Future<Output = Result<Option<Resource>, RequestError>> + Send {
        async move {
            let resources = crate::versions::provided(ctx, self.list_resources(ctx).await?);
            Ok(resources.into_iter().find(|resource| resource.uri == uri))
        }
    }

    /// The first resource template that serves `uri`, or `None` when none
    /// does.  The default lists the templates and finds the first whose URI
    /// template matches `uri`, or is `uri`, so that a completion can name
    /// the template by its URI template.
    fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> impl Future<Output = Result<Option<ResourceTemplate>, RequestError>> + Send {
        async move {
            let templates =
                crate::versions::provided(ctx, self.list_resource_templates(ctx).await?);
            Ok(crate::resources::serve::template_for(templates, uri))
        }
    }

    /// Reads the resource at the URI `params` names, or returns `Ok(None)`
    /// when the provider serves nothing there.
    fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
    ) -> impl Future<Output = Result<Option<ReadResourceResponse>, RequestError>> + Send {
        let _ = (params, ctx);
        std::future::ready(Ok(None))
    }

    /// Every prompt the provider serves.
    fn list_prompts(
        &self,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<Prompt>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(Vec::new()))
    }

    /// The prompt named `name`, or `None` when the provider has no such
    /// prompt.  The server asks it to find the provider that renders a get,
    /// and an `AuthMiddleware` checks what it returns.  The default lists
    /// the prompts and finds the one named `name`.
    fn get_prompt(
        &self,
        name: &str,
        ctx: &Context,
    ) -> impl Future<Output = Result<Option<Prompt>, RequestError>> + Send {
        async move {
            let prompts = crate::versions::provided(ctx, self.list_prompts(ctx).await?);
            Ok(prompts.into_iter().find(|prompt| prompt.name == name))
        }
    }

    /// Renders the prompt `params` names, or returns `Ok(None)` when the
    /// provider has no such prompt.
    fn render_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
    ) -> impl Future<Output = Result<Option<GetPromptResponse>, RequestError>> + Send {
        let _ = (params, ctx);
        std::future::ready(Ok(None))
    }

    /// Opens what the provider needs to serve, such as a connection to an
    /// upstream server.  The server's lifespan calls it once, after its
    /// extensions start, for each provider added before the lifespan
    /// started; when one fails, the server stops what started and does not
    /// serve.
    ///
    /// # Errors
    ///
    /// Returns the error that keeps the provider from starting.
    fn start(&self) -> impl Future<Output = Result<(), StartError>> + Send {
        std::future::ready(Ok(()))
    }

    /// Closes what [`start`](Self::start) opened.  The server calls it once
    /// when its lifespan ends, before its extensions stop, and waits at
    /// most 30 seconds for it.
    fn stop(&self) -> impl Future<Output = ()> + Send {
        std::future::ready(())
    }
}

/// What a boxed provider method returns.
type Answer<'a, T> = BoxFuture<'a, Result<T, RequestError>>;

/// The object-safe form of [`Provider`] that the server stores.
pub(crate) trait DynProvider: Send + Sync {
    fn list_tools<'a>(&'a self, ctx: &'a Context) -> Answer<'a, Vec<Tool>>;
    fn get_tool<'a>(&'a self, name: &'a str, ctx: &'a Context) -> Answer<'a, Option<Tool>>;
    fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Answer<'_, Option<CallToolResponse>>;
    fn tool_task_config<'a>(
        &'a self,
        name: &'a str,
        ctx: &'a Context,
    ) -> BoxFuture<'a, Option<TaskConfig>>;
    fn list_resources<'a>(&'a self, ctx: &'a Context) -> Answer<'a, Vec<Resource>>;
    fn list_resource_templates<'a>(&'a self, ctx: &'a Context)
    -> Answer<'a, Vec<ResourceTemplate>>;
    fn get_resource<'a>(&'a self, uri: &'a str, ctx: &'a Context) -> Answer<'a, Option<Resource>>;
    fn get_resource_template<'a>(
        &'a self,
        uri: &'a str,
        ctx: &'a Context,
    ) -> Answer<'a, Option<ResourceTemplate>>;
    fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
    ) -> Answer<'_, Option<ReadResourceResponse>>;
    fn list_prompts<'a>(&'a self, ctx: &'a Context) -> Answer<'a, Vec<Prompt>>;
    fn get_prompt<'a>(&'a self, name: &'a str, ctx: &'a Context) -> Answer<'a, Option<Prompt>>;
    fn render_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
    ) -> Answer<'_, Option<GetPromptResponse>>;
    fn start(&self) -> BoxFuture<'_, Result<(), StartError>>;
    fn stop(&self) -> BoxFuture<'_, ()>;
}

impl<P: Provider> DynProvider for P {
    fn list_tools<'a>(&'a self, ctx: &'a Context) -> Answer<'a, Vec<Tool>> {
        Provider::list_tools(self, ctx).boxed()
    }

    fn get_tool<'a>(&'a self, name: &'a str, ctx: &'a Context) -> Answer<'a, Option<Tool>> {
        Provider::get_tool(self, name, ctx).boxed()
    }

    fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Answer<'_, Option<CallToolResponse>> {
        Provider::call_tool(self, params, ctx).boxed()
    }

    fn tool_task_config<'a>(
        &'a self,
        name: &'a str,
        ctx: &'a Context,
    ) -> BoxFuture<'a, Option<TaskConfig>> {
        Provider::tool_task_config(self, name, ctx).boxed()
    }

    fn list_resources<'a>(&'a self, ctx: &'a Context) -> Answer<'a, Vec<Resource>> {
        Provider::list_resources(self, ctx).boxed()
    }

    fn list_resource_templates<'a>(
        &'a self,
        ctx: &'a Context,
    ) -> Answer<'a, Vec<ResourceTemplate>> {
        Provider::list_resource_templates(self, ctx).boxed()
    }

    fn get_resource<'a>(&'a self, uri: &'a str, ctx: &'a Context) -> Answer<'a, Option<Resource>> {
        Provider::get_resource(self, uri, ctx).boxed()
    }

    fn get_resource_template<'a>(
        &'a self,
        uri: &'a str,
        ctx: &'a Context,
    ) -> Answer<'a, Option<ResourceTemplate>> {
        Provider::get_resource_template(self, uri, ctx).boxed()
    }

    fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
    ) -> Answer<'_, Option<ReadResourceResponse>> {
        Provider::read_resource(self, params, ctx).boxed()
    }

    fn list_prompts<'a>(&'a self, ctx: &'a Context) -> Answer<'a, Vec<Prompt>> {
        Provider::list_prompts(self, ctx).boxed()
    }

    fn get_prompt<'a>(&'a self, name: &'a str, ctx: &'a Context) -> Answer<'a, Option<Prompt>> {
        Provider::get_prompt(self, name, ctx).boxed()
    }

    fn render_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
    ) -> Answer<'_, Option<GetPromptResponse>> {
        Provider::render_prompt(self, params, ctx).boxed()
    }

    fn start(&self) -> BoxFuture<'_, Result<(), StartError>> {
        Provider::start(self).boxed()
    }

    fn stop(&self) -> BoxFuture<'_, ()> {
        Provider::stop(self).boxed()
    }
}

/// One provider a server holds, with what it is for the loop check and
/// the log.
#[derive(Clone)]
pub(crate) struct Entry {
    /// The provider's type, which names it in a log line or a start error.
    name: Arc<str>,
    provider: Arc<dyn DynProvider>,
    /// The servers whose components the provider serves: the mounted
    /// server of a mount, and nothing for any other provider.
    serves: Option<ServerHandle>,
}

impl Entry {
    pub(crate) fn name(&self) -> &str {
        &self.name
    }
}

/// A server's providers, in the order they were added.  It is cheap to
/// clone, so a request clones it out of the registry and asks the
/// providers without holding the registry's lock.
#[derive(Clone, Default)]
pub(crate) struct Providers {
    list: Arc<[Entry]>,
}

impl fmt::Debug for Providers {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_list()
            .entries(self.list.iter().map(|entry| &*entry.name))
            .finish()
    }
}

impl Providers {
    fn add(&mut self, entry: Entry) {
        self.list = self.list.iter().cloned().chain([entry]).collect();
    }

    pub(crate) fn list(&self) -> &[Entry] {
        &self.list
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.list.is_empty()
    }

    /// The servers these providers serve components of, directly.
    pub(crate) fn served(&self) -> impl Iterator<Item = &ServerHandle> {
        self.list.iter().filter_map(|entry| entry.serves.as_ref())
    }
}

impl ServerHandle {
    /// The server's providers, cloned out of the registry, so that the
    /// caller asks them without holding its lock.
    pub(crate) fn providers(&self) -> Providers {
        self.read().providers.clone()
    }

    /// Adds `provider` after the server's other providers, serving its
    /// components in `namespace` when one is given.  Clients see its
    /// components on their next list, and every client listening for list
    /// changes is told that every list changed.
    ///
    /// A provider added after the server's lifespan has started is not
    /// started, as in Python: add a provider that needs its
    /// [`start`](Provider::start) before the server serves.
    pub fn add_provider(&self, provider: impl Provider, namespace: Option<&str>) {
        provider.registered(self, namespace);
        let name = std::any::type_name_of_val(&provider);
        self.add_entry(name, namespace::wrap(Arc::new(provider), namespace), None);
    }

    /// Records `provider` and announces that every list changed.
    fn add_entry(&self, name: &str, provider: Arc<dyn DynProvider>, serves: Option<ServerHandle>) {
        let entry = Entry {
            name: name.into(),
            provider,
            serves,
        };
        self.update(Changed::ALL, |components| components.providers.add(entry));
    }
}

impl FastMCP {
    /// Adds a [`Provider`] after the server's other providers, as
    /// [`ServerHandle::add_provider`] does.  With a `namespace`, the
    /// provider's tools and prompts are named `{namespace}_{name}` and its
    /// resources are at `scheme://{namespace}/rest`, as [`Namespace`]
    /// describes.
    #[must_use]
    pub fn add_provider(self, provider: impl Provider, namespace: Option<&str>) -> Self {
        self.handle().add_provider(provider, namespace);
        self
    }
}

/// The error of a mount that would make a server serve its own components.
pub(crate) fn mount_loop(parent: &ServerHandle, child: &ServerHandle) -> Error {
    Error::MountLoop {
        parent: parent.name(),
        child: child.name(),
    }
}
