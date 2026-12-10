//! Resources and resource templates.

#![expect(
    clippy::unused_self,
    clippy::unused_async,
    clippy::unused_async_trait_impl,
    reason = "a placeholder with the final signatures, which a later piece fills in"
)]

use crate::{Context, ProtocolError, protocol, server::state::StateRequirement};

/// The resources a server serves.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {}

impl Registry {
    pub(crate) fn is_empty(&self) -> bool {
        true
    }

    pub(crate) fn list(&self) -> Vec<protocol::Resource> {
        Vec::new()
    }

    pub(crate) fn list_templates(&self) -> Vec<protocol::ResourceTemplate> {
        Vec::new()
    }

    pub(crate) async fn read(
        &self,
        uri: &str,
        ctx: Context,
    ) -> Result<protocol::ReadResourceResult, ProtocolError> {
        let _ = ctx;
        Err(ProtocolError::not_found(format!("unknown resource: {uri}")))
    }

    pub(crate) fn required_state(&self) -> Vec<StateRequirement> {
        Vec::new()
    }
}
