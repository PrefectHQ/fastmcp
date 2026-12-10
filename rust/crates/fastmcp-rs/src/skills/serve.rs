//! Serving skills over `skills/list`, `skills/get`, and `skill://` resources.

#![expect(
    clippy::unused_self,
    reason = "a placeholder with the final signatures, which a later piece fills in"
)]

use crate::{ProtocolError, protocol};

/// The skills a server serves.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {}

impl Registry {
    pub(crate) fn is_empty(&self) -> bool {
        true
    }

    pub(crate) fn list(&self) -> Vec<protocol::Skill> {
        Vec::new()
    }

    pub(crate) fn get(&self, uri: &str) -> Result<protocol::GetSkillResult, ProtocolError> {
        Err(ProtocolError::invalid_params(format!(
            "unknown skill: {uri}"
        )))
    }

    pub(crate) fn resources(&self) -> Vec<protocol::Resource> {
        Vec::new()
    }

    pub(crate) fn read(&self, uri: &str) -> Result<protocol::ReadResourceResult, ProtocolError> {
        Err(ProtocolError::not_found(format!("unknown resource: {uri}")))
    }
}
