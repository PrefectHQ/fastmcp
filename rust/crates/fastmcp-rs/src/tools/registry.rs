//! The tools a server serves.

use super::Tool;
use crate::{ProtocolError, providers::Duplicates, server::state::StateRequirement};

/// The tools a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    tools: Vec<Tool>,
    pub(crate) duplicates: Duplicates,
}

impl Registry {
    /// Adds `tool`, or does what the server's
    /// [`OnDuplicate`](crate::providers::OnDuplicate) says with one whose
    /// name is taken.
    pub(crate) fn add(&mut self, tool: Tool) {
        let Some(index) = self.tools.iter().position(|t| t.name() == tool.name()) else {
            self.tools.push(tool);
            return;
        };
        if self.duplicates.replaces("tool", tool.name()) {
            self.tools[index] = tool;
        }
    }

    /// Adds `tool` as [`add`](Self::add) does, unless its name is taken
    /// and the server refuses duplicates.
    pub(crate) fn try_add(&mut self, tool: Tool) -> Result<(), crate::Error> {
        let taken = self.get(tool.name()).is_some();
        self.duplicates.check("tool", tool.name(), taken)?;
        self.add(tool);
        Ok(())
    }

    /// Removes the tool named `name`, and says whether there was one.
    pub(crate) fn remove(&mut self, name: &str) -> bool {
        let before = self.tools.len();
        self.tools.retain(|tool| tool.name() != name);
        self.tools.len() != before
    }

    /// The tool named `name` as clients list it, with its checks.
    pub(crate) fn guarded(&self, name: &str) -> Option<crate::auth::Guarded> {
        self.get(name).map(Tool::guarded)
    }

    pub(crate) fn get(&self, name: &str) -> Option<&Tool> {
        self.tools.iter().find(|tool| tool.name() == name)
    }

    /// An error for the first tool whose `x-mcp-header` annotations are
    /// not valid.
    pub(crate) fn check_headers(&self) -> Result<(), crate::Error> {
        self.tools.iter().try_for_each(Tool::check_header)
    }

    pub(crate) fn iter(&self) -> std::slice::Iter<'_, Tool> {
        self.tools.iter()
    }

    pub(crate) fn required_state(&self) -> Vec<StateRequirement> {
        self.tools.iter().flat_map(Tool::required_state).collect()
    }
}

/// The error for a tool the server does not have, as `tools/call` answers
/// it.
pub(crate) fn unknown(name: &str) -> ProtocolError {
    ProtocolError::invalid_params(format!("unknown tool: {name}"))
}
