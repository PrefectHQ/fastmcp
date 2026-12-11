//! Reading one component's definition from the live registry, with no
//! middleware.
//!
//! Middleware reads a component this way to decide about a request, such
//! as an authorization check on a tool's tags before it runs.  A lookup
//! sees the components as the server registered them, before any
//! middleware filters or adds to a list.

use super::ServerHandle;
use crate::protocol;

impl ServerHandle {
    /// The definition of the tool named `name`, as `tools/list` lists it
    /// before middleware runs, or `None` when the server has no such tool.
    pub fn get_tool(&self, name: &str) -> Option<protocol::Tool> {
        self.read().tools.definition(name)
    }

    /// The definition of the fixed resource at `uri`, as `resources/list`
    /// lists it before middleware runs.  A URI that only a template
    /// serves has none; see [`get_resource_template`](Self::get_resource_template).
    pub fn get_resource(&self, uri: &str) -> Option<protocol::Resource> {
        let resources = self.read().resources.list();
        resources.into_iter().find(|resource| resource.uri == uri)
    }

    /// The definition of the resource template that serves `uri`, the
    /// first registered that matches it, or `None` when no template does.
    pub fn get_resource_template(&self, uri: &str) -> Option<protocol::ResourceTemplate> {
        self.read().resources.template_for(uri)
    }

    /// The definition of the prompt named `name`, as `prompts/list` lists
    /// it before middleware runs, or `None` when the server has no such
    /// prompt.
    pub fn get_prompt(&self, name: &str) -> Option<protocol::Prompt> {
        let prompts = self.read().prompts.list();
        prompts.into_iter().find(|prompt| prompt.name == name)
    }
}
