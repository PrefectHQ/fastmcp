//! Prompts.

#![expect(
    clippy::unused_self,
    clippy::unused_async,
    clippy::unused_async_trait_impl,
    reason = "a placeholder with the final signatures, which a later piece fills in"
)]

use crate::{Context, ProtocolError, protocol, server::state::StateRequirement};

/// The prompts a server serves.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {}

impl Registry {
    pub(crate) fn is_empty(&self) -> bool {
        true
    }

    pub(crate) fn list(&self) -> Vec<protocol::Prompt> {
        Vec::new()
    }

    pub(crate) async fn get(
        &self,
        name: &str,
        arguments: Option<protocol::JsonObject>,
        ctx: Context,
    ) -> Result<protocol::GetPromptResult, ProtocolError> {
        let _ = (arguments, ctx);
        Err(ProtocolError::invalid_params(format!(
            "unknown prompt: {name}"
        )))
    }

    pub(crate) fn required_state(&self) -> Vec<StateRequirement> {
        Vec::new()
    }
}
