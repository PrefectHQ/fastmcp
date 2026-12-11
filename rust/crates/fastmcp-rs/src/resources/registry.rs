//! The resources and templates a server serves.

use serde_json::json;

use super::{Params, Resource};
use crate::{ProtocolError, protocol, server::state::StateRequirement};

/// The resources and templates a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    resources: Vec<Resource>,
}

impl Registry {
    pub(crate) fn add(&mut self, resource: Resource) {
        resource.warn_undeclared_completers();
        if let Some(index) = self.resources.iter().position(|r| r.uri == resource.uri) {
            tracing::warn!(
                uri = resource.uri,
                "replacing a resource registered earlier"
            );
            self.resources[index] = resource;
            return;
        }
        self.resources.push(resource);
    }

    /// Removes the resource or template registered at `uri`, and says
    /// whether there was one.
    pub(crate) fn remove(&mut self, uri: &str) -> bool {
        let before = self.resources.len();
        self.resources.retain(|resource| resource.uri != uri);
        self.resources.len() != before
    }

    pub(crate) fn list(&self) -> Vec<protocol::Resource> {
        let fixed = self.resources.iter().filter(|r| r.template.is_none());
        fixed.map(Resource::definition).collect()
    }

    pub(crate) fn list_templates(&self) -> Vec<protocol::ResourceTemplate> {
        let templates = self.resources.iter().filter(|r| r.template.is_some());
        templates.map(Resource::template_definition).collect()
    }

    /// The resource that serves `uri`, with its parameters: a fixed URI
    /// that equals it, else the first template it matches, in registration
    /// order.
    pub(crate) fn find(&self, uri: &str) -> Result<(Resource, Params), ProtocolError> {
        let fixed = self.resources.iter().filter(|r| r.template.is_none());
        let templates = self.resources.iter().filter(|r| r.template.is_some());
        let mut candidates = fixed.chain(templates);
        let found = candidates.find_map(|r| Some((r, r.params(uri)?)));
        let (resource, params) = found.ok_or_else(|| unknown(uri))?;
        Ok((resource.clone(), params?))
    }

    /// The first template that serves `uri`, in registration order.
    pub(crate) fn template_for(&self, uri: &str) -> Option<protocol::ResourceTemplate> {
        let mut templates = self.resources.iter().filter(|r| r.template.is_some());
        let template = templates.find(|r| r.params(uri).is_some());
        template.map(Resource::template_definition)
    }

    /// The template a completion request names: the one registered with
    /// this URI template, else the first that serves this URI, in
    /// registration order.
    pub(crate) fn find_template(&self, uri: &str) -> Option<&Resource> {
        let mut templates = self.resources.iter().filter(|r| r.template.is_some());
        let named = templates.clone().find(|r| r.uri == uri);
        named.or_else(|| templates.find(|r| r.params(uri).is_some()))
    }

    /// Whether any template completes a variable.
    pub(crate) fn completes(&self) -> bool {
        self.resources.iter().any(Resource::completes)
    }

    pub(crate) fn required_state(&self) -> Vec<StateRequirement> {
        let resources = self.resources.iter();
        resources.flat_map(Resource::required_state).collect()
    }
}

/// The error for a URI that no resource serves, with the URI in `data` as
/// SEP-2164 asks.
fn unknown(uri: &str) -> ProtocolError {
    ProtocolError::not_found(format!("unknown resource: {uri}")).with_data(json!({ "uri": uri }))
}
