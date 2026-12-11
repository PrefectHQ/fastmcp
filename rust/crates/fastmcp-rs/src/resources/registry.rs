//! The resources and templates a server serves.

use serde_json::json;

use super::{Params, Resource};
use crate::{ProtocolError, protocol, providers::Duplicates, server::state::StateRequirement};

/// The resources and templates a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    resources: Vec<Resource>,
    pub(crate) duplicates: Duplicates,
}

impl Registry {
    /// Adds `resource`, or does what the server's
    /// [`OnDuplicate`](crate::providers::OnDuplicate) says with one whose
    /// URI is taken.
    pub(crate) fn add(&mut self, resource: Resource) {
        resource.warn_undeclared_completers();
        let Some(index) = self.resources.iter().position(|r| r.uri == resource.uri) else {
            self.resources.push(resource);
            return;
        };
        if self.duplicates.replaces("resource", &resource.uri) {
            self.resources[index] = resource;
        }
    }

    /// Adds `resource` as [`add`](Self::add) does, unless its URI is taken
    /// and the server refuses duplicates.
    pub(crate) fn try_add(&mut self, resource: Resource) -> Result<(), crate::Error> {
        let taken = self.resources.iter().any(|r| r.uri == resource.uri);
        self.duplicates.check("resource", &resource.uri, taken)?;
        self.add(resource);
        Ok(())
    }

    /// The resource or template registered at `uri` as clients list it,
    /// with its checks.
    pub(crate) fn guarded(&self, uri: &str) -> Option<crate::auth::Guarded> {
        let found = self.resources.iter().find(|resource| resource.uri == uri);
        found.map(Resource::guarded)
    }

    /// Removes the resource or template registered at `uri`, and says
    /// whether there was one.
    pub(crate) fn remove(&mut self, uri: &str) -> bool {
        let before = self.resources.len();
        self.resources.retain(|resource| resource.uri != uri);
        self.resources.len() != before
    }

    pub(crate) fn iter(&self) -> std::slice::Iter<'_, Resource> {
        self.resources.iter()
    }

    pub(crate) fn list(&self) -> Vec<protocol::Resource> {
        let fixed = self.resources.iter().filter(|r| r.template.is_none());
        fixed.map(Resource::definition).collect()
    }

    /// The fixed resources and the templates that have no auth checks.
    pub(crate) fn list_unguarded(
        &self,
    ) -> (Vec<protocol::Resource>, Vec<protocol::ResourceTemplate>) {
        let unguarded = self.resources.iter().filter(|r| r.auth.is_empty());
        let (templates, fixed): (Vec<&Resource>, Vec<&Resource>) =
            unguarded.partition(|r| r.template.is_some());
        let fixed = fixed.into_iter().map(Resource::definition).collect();
        let templates = templates.into_iter().map(Resource::template_definition);
        (fixed, templates.collect())
    }

    /// The resource that serves `uri`, with its parameters: a fixed URI
    /// that equals it, else the first template it matches, in registration
    /// order, of those that `visible` keeps.
    pub(crate) fn find(
        &self,
        uri: &str,
        visible: impl Fn(&Resource) -> bool,
    ) -> Result<(Resource, Params), ProtocolError> {
        let fixed = self.resources.iter().filter(|r| r.template.is_none());
        let templates = self.resources.iter().filter(|r| r.template.is_some());
        let mut candidates = fixed.chain(templates).filter(|r| visible(r));
        let found = candidates.find_map(|r| Some((r, r.params(uri)?)));
        let (resource, params) = found.ok_or_else(|| unknown(uri))?;
        Ok((resource.clone(), params?))
    }

    /// The templates a completion request for `uri` may name, in the order
    /// it looks: those registered with this URI template, then those that
    /// serve this URI, each in registration order.
    pub(crate) fn completion_candidates(&self, uri: &str) -> Vec<Resource> {
        let templates = self.resources.iter().filter(|r| r.template.is_some());
        let named = templates.clone().filter(|r| r.uri == uri);
        let serving = templates.filter(|r| r.params(uri).is_some());
        named.chain(serving).cloned().collect()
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
pub(crate) fn unknown(uri: &str) -> ProtocolError {
    ProtocolError::not_found(format!("unknown resource: {uri}")).with_data(json!({ "uri": uri }))
}
