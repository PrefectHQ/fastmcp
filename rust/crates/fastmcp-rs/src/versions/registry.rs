//! Resolve a snapshot after releasing the registry lock. The caller's
//! checks can themselves read or change the live registry.

use std::collections::HashMap;

use serde_json::Value;

use super::{VersionFilter, VersionSpec, version_sort_key};
use crate::{
    ServerHandle,
    auth::{Access, Component, Guarded, Listing, Touched},
    protocol::{JsonObject, RequestMetaObject},
    resources::serve::Listed,
    transforms::{Transforms, VersionCandidate},
    visibility::Rules,
};

pub(crate) fn metadata(key: &str, value: Value) -> JsonObject {
    let fields = JsonObject::from_iter([(key.to_owned(), value)]);
    JsonObject::from_iter([("fastmcp".to_owned(), Value::Object(fields))])
}

impl<'a> Component<'a> {
    /// The component's version in `_meta.fastmcp.version`.
    pub fn version(&self) -> Option<&'a str> {
        self.meta()?.0.get("fastmcp")?.get("version")?.as_str()
    }
}

impl VersionSpec {
    pub(crate) fn requested(meta: &RequestMetaObject) -> Option<Self> {
        let value = meta.get("fastmcp")?.get("version")?;
        if let Some(version) = value.as_str() {
            return Some(Self::exact(version));
        }
        let spec: Self = serde_json::from_value(value.clone()).ok()?;
        (spec != Self::default()).then_some(spec)
    }
}

pub(crate) trait Entry {
    fn address(&self) -> &str;
    fn version_id(&self) -> Option<&str>;
    fn guarded_entry(&self) -> Guarded;
    fn set_versions(&mut self, versions: Vec<String>);
}

/// Notify only listeners that could see a removed version.
pub(crate) fn remove<T: Entry>(
    entries: &mut Vec<T>,
    address: &str,
    version: Option<&str>,
) -> Option<Touched> {
    let before = entries.len();
    let removed = entries.extract_if(.., |entry| {
        entry.address() == address && version.is_none_or(|v| entry.version_id() == Some(v))
    });
    let touched = Touched::new(removed.map(|entry| Some(entry.guarded_entry())));
    (entries.len() != before).then_some(touched)
}

struct Choice {
    selected: usize,
    versions: Vec<String>,
}

/// Select among the versions visible under both the registered and
/// transformed names. Hidden versions must never enter the metadata.
impl Rules {
    fn exposes_version(
        &self,
        entry: &dyn Entry,
        transforms: &Transforms,
        caller: Option<&Access>,
    ) -> bool {
        let mount = caller.and_then(|access| access.version_mount.as_deref());
        if !self.active() && mount.is_none() {
            return true;
        }
        let mut candidate = VersionCandidate(entry.guarded_entry().listing);
        let target = caller.and_then(|a| a.version_target.as_deref());
        self.project(&mut candidate, transforms, target)
            && mount.is_none_or(|mount| mount.allows(&mut candidate))
    }

    pub(super) fn project(
        &self,
        candidate: &mut VersionCandidate,
        transforms: &Transforms,
        target: Option<&str>,
    ) -> bool {
        for transform in transforms.list() {
            if !self.allows_source(candidate.0.component()) {
                return false;
            }
            transform.project_version(candidate);
        }
        if let Some(target) = target {
            if !self.allows_source(candidate.0.component()) {
                return false;
            }
            match &mut candidate.0 {
                Listing::Tool(tool) => tool.name = target.to_owned().into(),
                Listing::Prompt(prompt) => target.clone_into(&mut prompt.name),
                Listing::Resource(Listed::Resource(resource)) => {
                    target.clone_into(&mut resource.uri);
                }
                Listing::Resource(Listed::Template(template)) => {
                    // A provider may only know the concrete URI of a read.
                    if target.contains('{') {
                        target.clone_into(&mut template.uri_template);
                    }
                }
            }
        }
        self.allows(candidate.0.component())
    }
}

fn choose(
    candidates: &[(usize, &dyn Entry)],
    caller: Option<&Access>,
    filters: &[VersionFilter],
    rules: &Rules,
    transforms: &Transforms,
    layers: &[crate::auth::AuthChecks],
) -> Option<Choice> {
    let pinned = caller.and_then(|a| a.task_version.as_ref());
    let wanted = caller
        .filter(|a| a.task_version.is_none())
        .and_then(|a| a.requested.as_ref());
    let mut blocked = None;
    let mut available = Vec::new();
    for &(index, entry) in candidates {
        let version = entry.version_id();
        if pinned.is_some_and(|pin| pin.0.as_deref() != version) {
            continue;
        }
        if !filters.iter().all(|f| f.allows(version)) {
            continue;
        }
        let Some(version) = version else {
            return Some(Choice {
                selected: index,
                versions: Vec::new(),
            });
        };
        if wanted.is_some_and(|spec| !spec.matches(Some(version))) {
            continue;
        }
        if !rules.exposes_version(entry, transforms, caller) {
            // A disabled local registration shadows a provider's twin.
            // Keep a hidden definition only when there is no usable local
            // version. The usual source and final checks withhold it.
            blocked = Some(Choice {
                selected: index,
                versions: Vec::new(),
            });
            continue;
        }
        available.push((index, entry, version));
    }
    available.sort_by(|a, b| version_sort_key(Some(b.2)).cmp(&version_sort_key(Some(a.2))));
    // An explicit pin must not silently fall back to a different handler
    // when the newest matching version fails the caller's checks.
    if wanted.is_some() {
        available.truncate(1);
    }
    available.retain(|(_, entry, _)| {
        caller.is_none_or(|access| {
            let guarded = entry.guarded_entry();
            guarded.allowed_version(access, layers)
                && access.version_mount.as_ref().is_none_or(|mount| {
                    let mut candidate = VersionCandidate(guarded.listing);
                    for transform in transforms.list() {
                        transform.project_version(&mut candidate);
                    }
                    mount.authorized(access, &mut candidate)
                })
        })
    });
    let Some(&(selected, _, _)) = available.first() else {
        return blocked;
    };
    let versions = available
        .into_iter()
        .map(|(_, _, v)| v.to_owned())
        .collect();
    Some(Choice { selected, versions })
}

/// Keep each name in first registration order and use the same snapshot
/// for the selected definition, checks, and handler.
pub(crate) fn selected<T: Entry>(
    entries: Vec<T>,
    server: &ServerHandle,
    caller: Option<&Access>,
) -> Vec<T> {
    let (filters, layers, rules, transforms) = {
        let components = server.read();
        (
            components.version_filters.clone(),
            components.middleware.auth_checks(),
            caller
                .and_then(|access| access.listing_rules.clone())
                .unwrap_or_else(|| crate::sessions::overlay(server, components.visibility.clone())),
            components.transforms.clone(),
        )
    };
    select(entries, caller, &filters, &rules, &transforms, &layers)
}

pub(super) fn select<T: Entry>(
    entries: Vec<T>,
    caller: Option<&Access>,
    filters: &[VersionFilter],
    rules: &Rules,
    transforms: &Transforms,
    layers: &[crate::auth::AuthChecks],
) -> Vec<T> {
    if filters.is_empty()
        && caller.is_none_or(|a| a.task_version.is_none())
        && entries.iter().all(|e| e.version_id().is_none())
    {
        return entries;
    }
    // A custom transform can expose the same registration under several
    // names. Each alias can have its own newest visible version. Keep
    // eligible candidates separate until the transform has named them.
    if !transforms.is_empty() && rules.active() && caller.is_some_and(|a| a.listing_rules.is_some())
    {
        return entries
            .into_iter()
            .filter(|entry| {
                choose(
                    &[(0, entry)],
                    caller,
                    filters,
                    &Rules::default(),
                    transforms,
                    layers,
                )
                .is_some()
            })
            .collect();
    }
    let mut groups: Vec<Vec<(usize, &dyn Entry)>> = Vec::new();
    let mut slots = HashMap::new();
    for (index, entry) in entries.iter().enumerate() {
        let slot = slots.entry(entry.address()).or_insert_with(|| {
            groups.push(Vec::new());
            groups.len() - 1
        });
        groups[*slot].push((index, entry));
    }
    let choices: Vec<_> = groups
        .iter()
        .filter_map(|group| choose(group, caller, filters, rules, transforms, layers))
        .collect();
    let mut entries: Vec<_> = entries.into_iter().map(Some).collect();
    choices
        .into_iter()
        .filter_map(|choice| {
            let mut entry = entries[choice.selected].take()?;
            if !choice.versions.is_empty() {
                entry.set_versions(choice.versions);
            }
            Some(entry)
        })
        .collect()
}
