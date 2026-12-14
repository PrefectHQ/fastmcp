//! Transforms: changes to the components a server or a provider serves on
//! their way to the client, the port of Python `FastMCP`'s transforms.
//!
//! A [`Transform`] can rename a component, change its schema, hide it, or
//! add components of its own.  Add one to a server with
//! [`FastMCP::add_transform`], where it sees every component the server
//! serves, its own and its providers', or to one provider with
//! [`Transformed`].  The built-in transforms are Python's:
//!
//! - [`Namespace`](crate::providers::Namespace) prefixes names and URIs;
//! - [`ToolTransform`] renames and reshapes tools and their arguments;
//! - [`PromptsAsTools`] and [`ResourcesAsTools`] serve prompts and
//!   resources through tools;
//! - [`RegexSearch`] and [`Bm25Search`] list a search tool in place of
//!   the tools.

mod as_tools;
mod chain;
pub(crate) mod checks;
mod namespace;
mod provider;
mod search;
mod served;
pub(crate) mod server;
#[cfg(test)]
mod tests;
mod tool_transform;

use std::{fmt, sync::Arc};

pub use self::as_tools::{PromptsAsTools, ResourcesAsTools};
#[doc(hidden)]
pub use self::chain::DynTransform;
pub use self::search::{Bm25Search, RegexSearch, SearchOptions};
pub use self::tool_transform::{
    ArgTransform, Forward, ToolTransform, ToolTransformConfig, ToolTransformError,
};
pub use self::{
    chain::Next,
    provider::Transformed,
    served::{
        Kind, PromptKind, ResourceKind, Served, ServedPrompt, ServedResource, ServedTemplate,
        ServedTool, TemplateKind, ToolKind,
    },
};
use crate::{Context, FastMCP, ServerHandle, middleware::RequestError, server::changes::Changed};

/// A registration considered for version selection before the async
/// transform pipeline runs. Built-in renames project its visible identity.
#[doc(hidden)]
#[derive(Debug)]
pub struct VersionCandidate(pub(crate) crate::auth::Listing);

/// A change to the components a server or a provider serves, the port of
/// Python `FastMCP`'s `Transform`.
///
/// The list methods get every component of a kind from the layer below and
/// return the components to show, so a transform can rename, change, drop
/// or add components.  The lookup methods answer for one component,
/// middleware style: they get the name or URI the client asked for, and
/// [`Next`], which asks the layer below.  A transform that renames a
/// component maps the name back before it asks `next`, and answers `None`
/// for the old name, so that what a list shows is what a request reaches.
///
/// Transforms stack in the order they are added: the first is closest to
/// the components, and each later one sees what the earlier ones made of
/// them.  They run after the server's middleware, as its terminal
/// function, so middleware sees the transformed lists and the names the
/// client sends.  A transform sees only the components the caller may see,
/// after their [auth checks](crate::auth), and those checks run again on
/// each component as the transforms leave it.
///
/// Every method has a default that passes the layer below through, so a
/// transform implements only what it changes, with `async fn`.  An error
/// or a panic in a transform fails the request, so a component is never
/// served past a transform that could not decide about it.
pub trait Transform: Send + Sync + 'static {
    #[doc(hidden)]
    fn project_version(&self, _candidate: &mut VersionCandidate) {}
    /// The tools to list in place of `tools`.
    fn list_tools(
        &self,
        tools: Vec<ServedTool>,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(tools))
    }

    /// The tool a `tools/call` of `name` reaches, or `None` when there is
    /// none.
    fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> impl Future<Output = Result<Option<ServedTool>, RequestError>> + Send {
        async move { next.get(name, ctx).await }
    }

    /// The fixed resources to list in place of `resources`.
    fn list_resources(
        &self,
        resources: Vec<ServedResource>,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<ServedResource>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(resources))
    }

    /// The fixed resource a `resources/read` of `uri` reaches, or `None`
    /// when there is none.
    fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
        next: Next<'_, ResourceKind>,
    ) -> impl Future<Output = Result<Option<ServedResource>, RequestError>> + Send {
        async move { next.get(uri, ctx).await }
    }

    /// The resource templates to list in place of `templates`.
    fn list_resource_templates(
        &self,
        templates: Vec<ServedTemplate>,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTemplate>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(templates))
    }

    /// The resource template a `resources/read` of `uri` reaches when no
    /// fixed resource does, or `None` when there is none.  A completion
    /// names a template by its URI template, which this answers too.
    fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
        next: Next<'_, TemplateKind>,
    ) -> impl Future<Output = Result<Option<ServedTemplate>, RequestError>> + Send {
        async move { next.get(uri, ctx).await }
    }

    /// The prompts to list in place of `prompts`.
    fn list_prompts(
        &self,
        prompts: Vec<ServedPrompt>,
        ctx: &Context,
    ) -> impl Future<Output = Result<Vec<ServedPrompt>, RequestError>> + Send {
        let _ = ctx;
        std::future::ready(Ok(prompts))
    }

    /// The prompt a `prompts/get` of `name` reaches, or `None` when there
    /// is none.
    fn get_prompt(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, PromptKind>,
    ) -> impl Future<Output = Result<Option<ServedPrompt>, RequestError>> + Send {
        async move { next.get(name, ctx).await }
    }
}

/// A stack of transforms, the first closest to the components.  It is
/// cheap to clone, so a request clones it out of the registry and runs the
/// transforms without holding the registry's lock.
#[derive(Clone, Default)]
pub(crate) struct Transforms {
    list: Arc<[Arc<dyn DynTransform>]>,
    names: Arc<[&'static str]>,
}

impl fmt::Debug for Transforms {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_list().entries(self.names.iter()).finish()
    }
}

impl Transforms {
    pub(crate) fn push(&mut self, transform: impl Transform) {
        let name = std::any::type_name_of_val(&transform);
        self.list = self
            .list
            .iter()
            .cloned()
            .chain([Arc::new(transform) as _])
            .collect();
        self.names = self.names.iter().copied().chain([name]).collect();
    }

    pub(crate) fn list(&self) -> &[Arc<dyn DynTransform>] {
        &self.list
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.list.is_empty()
    }
}

impl ServerHandle {
    /// Adds `transform` after the server's other transforms, so that it
    /// sees what they leave of every component the server serves, as
    /// Python `FastMCP`'s `add_transform` does.  Clients see the change on
    /// their next request, and every client listening for list changes is
    /// told that every list changed.
    pub fn add_transform(&self, transform: impl Transform) {
        self.update(Changed::ALL, |components| {
            components.transforms.push(transform);
        });
    }

    /// The server's transforms, cloned out of the registry.
    pub(crate) fn transforms(&self) -> Transforms {
        self.read().transforms.clone()
    }
}

impl FastMCP {
    /// Adds a [`Transform`] after the server's other transforms, as
    /// [`ServerHandle::add_transform`] does.
    #[must_use]
    pub fn add_transform(self, transform: impl Transform) -> Self {
        self.handle().add_transform(transform);
        self
    }
}
