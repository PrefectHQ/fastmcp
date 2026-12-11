//! The prompts a server serves.

use super::Prompt;
use crate::{ProtocolError, server::state::StateRequirement};

/// The prompts a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    prompts: Vec<Prompt>,
}

impl Registry {
    pub(crate) fn add(&mut self, prompt: Prompt) {
        prompt.warn_undeclared_completers();
        let prompt = prompt.titled();
        if let Some(index) = self.prompts.iter().position(|p| p.name() == prompt.name()) {
            tracing::warn!(
                prompt = prompt.name(),
                "replacing a prompt registered earlier"
            );
            self.prompts[index] = prompt;
            return;
        }
        self.prompts.push(prompt);
    }

    /// Removes the prompt named `name`, and says whether there was one.
    pub(crate) fn remove(&mut self, name: &str) -> bool {
        let before = self.prompts.len();
        self.prompts.retain(|prompt| prompt.name() != name);
        self.prompts.len() != before
    }

    pub(crate) fn iter(&self) -> std::slice::Iter<'_, Prompt> {
        self.prompts.iter()
    }

    /// The prompt named `name` as clients list it, with its checks.
    pub(crate) fn guarded(&self, name: &str) -> Option<crate::auth::Guarded> {
        let found = self.prompts.iter().find(|prompt| prompt.name() == name);
        found.map(Prompt::guarded)
    }

    pub(crate) fn get(&self, name: &str) -> Option<Prompt> {
        self.prompts
            .iter()
            .find(|prompt| prompt.name() == name)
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

pub(super) fn unknown(name: &str) -> ProtocolError {
    ProtocolError::invalid_params(format!("unknown prompt: {name}"))
}
