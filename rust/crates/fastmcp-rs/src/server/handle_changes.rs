//! Removing components from a running server, and telling clients about
//! changes the registry cannot see.

use super::{changes::Changed, handle::ServerHandle};
use crate::auth::Touched;

impl ServerHandle {
    /// Removes the tool named `name` from the running server.  Returns
    /// whether there was one; the server is unchanged, and no one is told,
    /// when there was not.
    pub fn remove_tool(&self, name: &str) -> bool {
        self.update_touching(|components| {
            let removed = Touched::new([components.tools.guarded(name)]);
            components
                .tools
                .remove(name)
                .then_some((Changed::TOOLS, removed))
        })
    }

    /// Removes the resource or resource template registered at `uri`, which
    /// for a template is its URI template.  Returns whether there was one.
    ///
    /// A skill's files are served by the skill, not registered as resources,
    /// so this removes none of them and returns `false` for their URIs.
    pub fn remove_resource(&self, uri: &str) -> bool {
        self.update_touching(|components| {
            let removed = Touched::new([components.resources.guarded(uri)]);
            components
                .resources
                .remove(uri)
                .then_some((Changed::RESOURCES, removed))
        })
    }

    /// Removes the prompt named `name` from the running server.  Returns
    /// whether there was one.
    pub fn remove_prompt(&self, name: &str) -> bool {
        self.update_touching(|components| {
            let removed = Touched::new([components.prompts.guarded(name)]);
            components
                .prompts
                .remove(name)
                .then_some((Changed::PROMPTS, removed))
        })
    }

    /// Tells every client listening for tool list changes that the tools
    /// changed.  Use it when something the registry does not hold changes
    /// what `tools/list` answers, such as a middleware's filter.
    pub fn notify_tools_changed(&self) {
        self.announce(Changed::TOOLS);
    }

    /// Tells every client listening for prompt list changes that the
    /// prompts changed.
    pub fn notify_prompts_changed(&self) {
        self.announce(Changed::PROMPTS);
    }

    /// Tells every client listening for resource list changes that the
    /// resources or resource templates changed.
    pub fn notify_resources_changed(&self) {
        self.announce(Changed::RESOURCES);
    }

    /// Tells every client that subscribed to `uri`, and may read it, that
    /// the resource's contents changed, with
    /// `notifications/resources/updated`.  Nothing
    /// checks that a resource is registered at `uri`, because a template or
    /// a provider can serve it.
    pub fn notify_resource_updated(&self, uri: &str) {
        self.shared.updates.publish(uri);
    }
}

#[cfg(test)]
mod tests;
