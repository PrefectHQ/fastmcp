//! Server-wide rules for which components can be listed and used.
//!
//! [`FastMCP::disable`] hides the components a [`Match`] selects.
//! [`ServerHandle::enable`] can restore them on a running server.
//! Authorization still applies to every enabled component.

mod changes;
mod dispatch;
pub(crate) use changes::Change;
pub(crate) use dispatch::Dispatch;

use std::{collections::BTreeSet, sync::Arc};

use crate::{FastMCP, ServerHandle, auth::Component, server::Changed, versions::VersionSpec};
use serde::{Deserialize, Serialize};

/// The kinds of component a [`Match`] selects.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum ComponentKind {
    /// A tool.
    Tool,
    /// A prompt.
    Prompt,
    /// A resource at a fixed URI.
    Resource,
    /// A resource template.
    Template,
}

impl ComponentKind {
    /// The key of a component with this name, URI or URI template and version.
    /// An unversioned key always ends in `@`, even if the URI contains `@`.
    pub fn key(self, address: &str, version: Option<&str>) -> String {
        let kind = match self {
            Self::Tool => "tool",
            Self::Prompt => "prompt",
            Self::Resource => "resource",
            Self::Template => "template",
        };
        format!("{kind}:{address}@{}", version.unwrap_or_default())
    }
}

impl<'a> Component<'a> {
    pub(crate) fn identity(self) -> (ComponentKind, &'a str, &'a str) {
        match self {
            Self::Tool(t) => (ComponentKind::Tool, &t.name, &t.name),
            Self::Prompt(p) => (ComponentKind::Prompt, &p.name, &p.name),
            Self::Resource(r) => (ComponentKind::Resource, &r.name, &r.uri),
            Self::ResourceTemplate(t) => (ComponentKind::Template, &t.name, &t.uri_template),
        }
    }

    /// The key to use with [`Match::keys`].
    pub fn key(self) -> String {
        let (kind, _, address) = self.identity();
        kind.key(address, self.version())
    }
}

/// Selects components for a visibility rule. A component must meet every
/// supplied criterion, and any one value within a criterion suffices.
/// An empty selector matches nothing. [`Match::all`] matches everything.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[must_use]
pub struct Match {
    #[serde(rename = "match_all")]
    all: bool,
    names: Option<BTreeSet<String>>,
    keys: Option<BTreeSet<String>>,
    tags: Option<BTreeSet<String>>,
    #[serde(rename = "components")]
    kinds: Option<Vec<ComponentKind>>,
    #[serde(serialize_with = "serialize_version")]
    version: Option<VersionSpec>,
}

#[expect(
    clippy::ref_option,
    reason = "serde passes the entire field by reference"
)]
fn serialize_version<S: serde::Serializer>(
    version: &Option<VersionSpec>,
    serializer: S,
) -> Result<S::Ok, S::Error> {
    version
        .as_ref()
        .map(|v| serde_json::json!({"eq":v.eq,"gte":v.gte,"lt":v.lt}))
        .serialize(serializer)
}

impl Match {
    pub(crate) fn normalized(mut self) -> Self {
        self.tags = self.tags.filter(|tags| !tags.is_empty());
        self.kinds = self.kinds.filter(|kinds| !kinds.is_empty());
        if let Some(kinds) = &mut self.kinds {
            kinds.sort_by_key(|kind| kind.key("", None));
            kinds.dedup();
        }
        self
    }

    /// Match every component, regardless of any other criteria.
    pub fn all() -> Self {
        Self {
            all: true,
            ..Self::default()
        }
    }

    /// Select by name, URI or URI template.
    pub fn names(mut self, names: impl IntoIterator<Item = impl Into<String>>) -> Self {
        self.names = Some(names.into_iter().map(Into::into).collect());
        self
    }

    /// Select by exact [component key](ComponentKind::key), such as `tool:read@`.
    pub fn keys(mut self, keys: impl IntoIterator<Item = impl Into<String>>) -> Self {
        let keys = keys
            .into_iter()
            .map(Into::into)
            .collect::<BTreeSet<String>>();
        for key in &keys {
            if !key.contains('@') {
                tracing::warn!(%key, "a key without the '@' version delimiter matches nothing");
            }
        }
        self.keys = Some(keys);
        self
    }

    /// Select components that have at least one of these tags.
    pub fn tags(mut self, tags: impl IntoIterator<Item = impl Into<String>>) -> Self {
        self.tags = Some(tags.into_iter().map(Into::into).collect());
        self
    }

    /// Select components of any of the given kinds.
    pub fn components(mut self, kinds: impl IntoIterator<Item = ComponentKind>) -> Self {
        self.kinds = Some(kinds.into_iter().collect());
        self
    }

    /// Select only versioned components matching this exact version or range.
    pub fn version(mut self, version: VersionSpec) -> Self {
        self.version = Some(version);
        self
    }

    /// Whether a component meets this selector's criteria.
    pub fn matches(&self, component: Component<'_>) -> bool {
        let (kind, name, address) = component.identity();
        self.all
            || (*self != Self::default()
                && self
                    .version
                    .as_ref()
                    .is_none_or(|spec| spec.matches_versioned(component.version()))
                && self
                    .kinds
                    .as_ref()
                    .is_none_or(|kinds| kinds.contains(&kind))
                && self
                    .names
                    .as_ref()
                    .is_none_or(|names| names.contains(name) || names.contains(address))
                && self
                    .keys
                    .as_ref()
                    .is_none_or(|keys| keys.contains(&component.key()))
                && self
                    .tags
                    .as_ref()
                    .is_none_or(|tags| component.tags().iter().any(|tag| tags.contains(*tag))))
    }
}

/// The last rule that matches decides. An allowlist resets the default
/// and supersedes all prior rules in one write.
#[derive(Clone, Debug, Default)]
pub(crate) struct Rules {
    only: bool,
    global: Arc<Vec<(Match, bool)>>,
    caller: Arc<[(Match, bool)]>,
}

impl Rules {
    pub(crate) fn overlay(mut self, caller: Arc<[(Match, bool)]>) -> Self {
        self.caller = caller;
        self
    }

    pub(crate) fn active(&self) -> bool {
        !self.global.is_empty() || !self.caller.is_empty()
    }

    fn decision(&self, component: Component<'_>) -> Option<bool> {
        self.global
            .iter()
            .chain(self.caller.iter())
            .rev()
            .find(|(selector, _)| selector.matches(component))
            .map(|(_, enabled)| *enabled)
    }

    pub(crate) fn allows(&self, component: Component<'_>) -> bool {
        self.decision(component).unwrap_or(!self.only)
    }

    /// An explicit disable must survive a rename or a change of tags.
    /// The allowlist default applies only to the final, served identity.
    pub(crate) fn allows_source(&self, component: Component<'_>) -> bool {
        self.decision(component).unwrap_or(true)
    }
}

impl ServerHandle {
    /// Hide matching components from discovery and requests.
    pub fn disable(&self, selector: Match) {
        self.change_visibility(selector, false, false);
    }

    /// Make matching components available subject to authorization.
    pub fn enable(&self, selector: Match) {
        self.change_visibility(selector, true, false);
    }

    /// Hide every component except those selected. Later rules may override this.
    pub fn enable_only(&self, selector: Match) {
        self.change_visibility(selector, true, true);
    }

    fn change_visibility(&self, selector: Match, enabled: bool, only: bool) {
        let change = self.update(Changed::NONE, |components| {
            let rules = &mut components.visibility;
            let before = rules.clone();
            if only || selector.all {
                rules.only = only;
                rules.global = Arc::default();
            }
            let list = Arc::make_mut(&mut rules.global);
            list.retain(|(old, _)| old != &selector);
            list.push((selector, enabled));
            Change::new(self, before, rules.clone())
        });
        self.shared.changes.visibility_changed(Changed::ALL, change);
    }

    pub(crate) fn visibility(&self) -> Rules {
        crate::sessions::overlay(self, self.read().visibility.clone())
    }
}

impl FastMCP {
    /// Hide matching components, as [`ServerHandle::disable`] does.
    #[must_use]
    pub fn disable(self, selector: Match) -> Self {
        self.handle().disable(selector);
        self
    }

    /// Enable matching components, as [`ServerHandle::enable`] does.
    #[must_use]
    pub fn enable(self, selector: Match) -> Self {
        self.handle().enable(selector);
        self
    }

    /// Replace earlier rules with an allowlist, as [`ServerHandle::enable_only`] does.
    #[must_use]
    pub fn enable_only(self, selector: Match) -> Self {
        self.handle().enable_only(selector);
        self
    }
}

#[cfg(test)]
mod tests;
