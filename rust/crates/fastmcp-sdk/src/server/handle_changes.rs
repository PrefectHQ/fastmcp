//! Removing components from a running server, and telling clients about
//! changes the registry cannot see.

use super::{changes::Changed, handle::ServerHandle};

impl ServerHandle {
    /// Removes every version of the tool at `name`.
    /// Returns whether the registry changed.
    pub fn remove_tool(&self, name: &str) -> bool {
        self.update_touching(|components| {
            let removed = components.tools.remove(name, None)?;
            Some((Changed::TOOLS, removed))
        })
    }

    /// Removes one exact version spelling of the tool at `name`.
    /// Returns whether the registry changed.
    pub fn remove_tool_version(&self, name: &str, version: &str) -> bool {
        self.update_touching(|components| {
            let removed = components.tools.remove(name, Some(version))?;
            Some((Changed::TOOLS, removed))
        })
    }

    /// Removes every version of the resource or template at `uri`.
    /// For a template, pass the URI template itself.
    /// Returns whether the registry changed.
    pub fn remove_resource(&self, uri: &str) -> bool {
        self.update_touching(|components| {
            let removed = components.resources.remove(uri, None)?;
            Some((Changed::RESOURCES, removed))
        })
    }

    /// Removes one exact version spelling of the resource or template at `uri`.
    /// For a template, pass the URI template itself.
    /// Returns whether the registry changed.
    pub fn remove_resource_version(&self, uri: &str, version: &str) -> bool {
        self.update_touching(|components| {
            let removed = components.resources.remove(uri, Some(version))?;
            Some((Changed::RESOURCES, removed))
        })
    }

    /// Removes every version of the prompt at `name`.
    /// Returns whether the registry changed.
    pub fn remove_prompt(&self, name: &str) -> bool {
        self.update_touching(|components| {
            let removed = components.prompts.remove(name, None)?;
            Some((Changed::PROMPTS, removed))
        })
    }

    /// Removes one exact version spelling of the prompt at `name`.
    /// Returns whether the registry changed.
    pub fn remove_prompt_version(&self, name: &str, version: &str) -> bool {
        self.update_touching(|components| {
            let removed = components.prompts.remove(name, Some(version))?;
            Some((Changed::PROMPTS, removed))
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
        self.shared.changes.invalidate();
        self.shared.updates.publish(uri);
    }
}

#[cfg(test)]
mod tests;
