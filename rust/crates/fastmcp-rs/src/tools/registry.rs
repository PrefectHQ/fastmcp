//! The tools a server serves.

use super::Tool;
use crate::{protocol, server::state::StateRequirement};

/// The tools a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    tools: Vec<Tool>,
}

impl Registry {
    pub(crate) fn add(&mut self, tool: Tool) {
        if let Some(index) = self.tools.iter().position(|t| t.name() == tool.name()) {
            tracing::warn!(tool = tool.name(), "replacing a tool registered earlier");
            self.tools[index] = tool;
            return;
        }
        self.tools.push(tool);
    }

    /// Removes the tool named `name`, and says whether there was one.
    pub(crate) fn remove(&mut self, name: &str) -> bool {
        let before = self.tools.len();
        self.tools.retain(|tool| tool.name() != name);
        self.tools.len() != before
    }

    pub(crate) fn get(&self, name: &str) -> Option<&Tool> {
        self.tools.iter().find(|tool| tool.name() == name)
    }

    pub(crate) fn definition(&self, name: &str) -> Option<protocol::Tool> {
        self.get(name).map(|tool| tool.definition().clone())
    }

    /// An error for the first tool whose `x-mcp-header` annotations are
    /// not valid.
    pub(crate) fn check_headers(&self) -> Result<(), crate::Error> {
        self.tools.iter().try_for_each(Tool::check_header)
    }

    pub(crate) fn list(&self) -> Vec<protocol::Tool> {
        self.tools
            .iter()
            .map(|tool| tool.definition().clone())
            .collect()
    }

    pub(crate) fn required_state(&self) -> Vec<StateRequirement> {
        self.tools.iter().flat_map(Tool::required_state).collect()
    }
}
