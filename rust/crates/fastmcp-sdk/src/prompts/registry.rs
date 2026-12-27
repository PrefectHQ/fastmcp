//! The prompts a server serves.

use super::Prompt;
use crate::versions::Entry;
use crate::{ProtocolError, providers::Duplicates, server::state::StateRequirement};

/// The prompts a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    prompts: Vec<Prompt>,
    pub(crate) duplicates: Duplicates,
}

impl Entry for Prompt {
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
    pub(crate) fn selected_prompt(
        &self,
        name: &str,
        caller: Option<&crate::auth::Access>,
    ) -> Option<Prompt> {
        let matching = self
            .read()
            .prompts
            .iter()
            .filter(|e| e.address() == name)
            .cloned()
            .collect();
        crate::versions::selected(matching, self, caller).pop()
    }

    pub(crate) fn selected_prompts(&self, caller: Option<&crate::auth::Access>) -> Registry {
        let mut registry = self.read().prompts.clone();
        registry.prompts = crate::versions::selected(registry.prompts, self, caller);
        registry
    }
}

impl Registry {
    /// Adds `prompt`, or does what the server's
    /// [`OnDuplicate`](crate::providers::OnDuplicate) says with one whose
    /// name is taken.
    pub(crate) fn add(&mut self, prompt: Prompt) {
        prompt.warn_undeclared_completers();
        let prompt = prompt.titled();
        self.duplicates.insert("prompt", &mut self.prompts, prompt);
    }

    /// Adds `prompt` as [`add`](Self::add) does, unless its name is taken
    /// and the server refuses duplicates.
    pub(crate) fn try_add(&mut self, prompt: Prompt) -> Result<(), crate::Error> {
        self.duplicates.check("prompt", &self.prompts, &prompt)?;
        self.add(prompt);
        Ok(())
    }

    pub(crate) fn remove(
        &mut self,
        name: &str,
        version: Option<&str>,
    ) -> Option<crate::auth::Touched> {
        crate::versions::remove(&mut self.prompts, name, version)
    }

    pub(crate) fn iter(&self) -> std::slice::Iter<'_, Prompt> {
        self.prompts.iter()
    }

    /// The prompt named `name` as clients list it, with its checks.
    pub(crate) fn guarded(&self, replacement: &Prompt) -> Option<crate::auth::Guarded> {
        self.prompts
            .iter()
            .find(|e| {
                e.address() == replacement.address() && e.version_id() == replacement.version_id()
            })
            .map(Prompt::guarded)
    }

    pub(crate) fn get(&self, name: &str, version: Option<&str>) -> Option<Prompt> {
        self.prompts
            .iter()
            .find(|prompt| prompt.name() == name && prompt.version_id() == version)
            .cloned()
    }

    /// Whether any prompt completes an argument.
    pub(crate) fn completes(&self) -> bool {
        self.prompts.iter().any(Prompt::completes)
    }

    pub(crate) fn required_state(&self) -> Vec<StateRequirement> {
        self.prompts
            .iter()
            .flat_map(Prompt::required_state)
            .collect()
    }
}

pub(crate) fn unknown(name: &str) -> ProtocolError {
    ProtocolError::invalid_params(format!("unknown prompt: {name}"))
}
