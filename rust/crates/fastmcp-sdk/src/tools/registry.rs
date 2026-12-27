//! The tools a server serves.

use super::Tool;
use crate::versions::Entry;
use crate::{ProtocolError, providers::Duplicates, server::state::StateRequirement};

/// The tools a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    tools: Vec<Tool>,
    pub(crate) duplicates: Duplicates,
}

impl Entry for Tool {
    fn address(&self) -> &str {
        self.name()
    }
    fn version_id(&self) -> Option<&str> {
        self.definition
            .meta
            .as_ref()?
            .0
            .get("fastmcp")?
            .get("version")?
            .as_str()
    }
    fn guarded_entry(&self) -> crate::auth::Guarded {
        self.guarded()
    }
    fn set_versions(&mut self, versions: Vec<String>) {
        let patch = crate::versions::metadata("versions", serde_json::json!(versions));
        let current = self.definition.meta.take().unwrap_or_default();
        self.definition.meta = Some(crate::protocol::MetaObject(crate::tools::merge(
            current.0, patch,
        )));
    }
}

impl crate::ServerHandle {
    pub(crate) fn selected_tool(
        &self,
        name: &str,
        caller: Option<&crate::auth::Access>,
    ) -> Option<Tool> {
        let matching = self
            .read()
            .tools
            .iter()
            .filter(|e| e.address() == name)
            .cloned()
            .collect();
        crate::versions::selected(matching, self, caller).pop()
    }

    pub(crate) fn selected_tools(&self, caller: Option<&crate::auth::Access>) -> Registry {
        let mut registry = self.read().tools.clone();
        registry.tools = crate::versions::selected(registry.tools, self, caller);
        registry
    }
}

impl Registry {
    /// Adds `tool`, or does what the server's
    /// [`OnDuplicate`](crate::providers::OnDuplicate) says with one whose
    /// name is taken.
    pub(crate) fn add(&mut self, tool: Tool) {
        self.duplicates.insert("tool", &mut self.tools, tool);
    }

    /// Adds `tool` as [`add`](Self::add) does, unless its name is taken
    /// and the server refuses duplicates.
    pub(crate) fn try_add(&mut self, tool: Tool) -> Result<(), crate::Error> {
        self.duplicates.check("tool", &self.tools, &tool)?;
        self.add(tool);
        Ok(())
    }

    pub(crate) fn remove(
        &mut self,
        name: &str,
        version: Option<&str>,
    ) -> Option<crate::auth::Touched> {
        crate::versions::remove(&mut self.tools, name, version)
    }

    /// The tool named `name` as clients list it, with its checks.
    pub(crate) fn guarded(&self, replacement: &Tool) -> Option<crate::auth::Guarded> {
        self.tools
            .iter()
            .find(|e| {
                e.address() == replacement.address() && e.version_id() == replacement.version_id()
            })
            .map(Tool::guarded)
    }

    pub(crate) fn get(&self, name: &str, version: Option<&str>) -> Option<&Tool> {
        self.tools
            .iter()
            .find(|tool| tool.name() == name && tool.version_id() == version)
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
