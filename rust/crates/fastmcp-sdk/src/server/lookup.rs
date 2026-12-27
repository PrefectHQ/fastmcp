//! Reading one component's definition from the live registry and tool
//! injectors without running the middleware chain.
//!
//! Middleware reads a component this way to decide about a request, such
//! as an authorization check on a tool's tags before it runs.  Inside a
//! request, a lookup finds a component only when the request's caller
//! passes the component's own [auth checks](crate::auth), as Python's
//! `get_tool` does with the current token.  Outside any request, such as
//! in a task a handler spawned, it finds every component.
//!
//! These lookups read the registry by the names and URIs components are
//! registered under, below the server's [transforms](crate::transforms).
//! [`ServerHandle::served_tool`] finds a tool by the name a client calls
//! it, through the transforms.

use super::ServerHandle;
use crate::{
    Context,
    auth::{Component, current_caller},
    middleware, prompts, protocol, resources, tools,
};

impl ServerHandle {
    pub(crate) fn injected_tool(
        &self,
        name: &str,
        ctx: Option<&Context>,
    ) -> Option<Result<protocol::Tool, middleware::RequestError>> {
        let injectors = self.read().middleware.injectors();
        injectors
            .iter()
            .find_map(|injector| injector.lookup(name, ctx))
    }

    /// The definition of the tool named `name`, or `None` when the server
    /// has no such tool or the request's caller may not see it. An injected
    /// tool takes precedence unless hidden by its guard. The guard runs
    /// only when the lookup has a request context.
    pub fn get_tool(&self, name: &str) -> Option<protocol::Tool> {
        let ctx = middleware::CURRENT
            .try_with(Clone::clone)
            .ok()
            .filter(|ctx| std::sync::Arc::ptr_eq(&self.shared, &ctx.server().shared));
        self.injected_tool(name, ctx.as_ref())
            .map_or_else(
                || tools::serve::found(self, current_caller().as_ref(), name),
                Result::ok,
            )
            .filter(|item| self.visibility().allows(Component::Tool(item)))
    }

    /// The definition of the fixed resource at `uri`, or `None` when the
    /// request's caller may not see it.  A URI that only a template serves
    /// has none; see [`get_resource_template`](Self::get_resource_template).
    pub fn get_resource(&self, uri: &str) -> Option<protocol::Resource> {
        resources::serve::fixed_at(self, current_caller().as_ref(), uri)
            .filter(|item| self.visibility().allows(Component::Resource(item)))
    }

    /// The definition of the resource template that serves `uri`, the
    /// first registered that matches it of those the request's caller may
    /// see, or `None` when no such template does.
    pub fn get_resource_template(&self, uri: &str) -> Option<protocol::ResourceTemplate> {
        resources::serve::template_serving(self, current_caller().as_ref(), uri)
            .filter(|item| self.visibility().allows(Component::ResourceTemplate(item)))
    }

    /// The definition of the prompt named `name`, or `None` when the
    /// server has no such prompt or the request's caller may not see it.
    pub fn get_prompt(&self, name: &str) -> Option<protocol::Prompt> {
        prompts::serve::found(self, current_caller().as_ref(), name)
            .filter(|item| self.visibility().allows(Component::Prompt(item)))
    }
}
