//! A mount exposes one version per address. Choose it with the parent's
//! rules before collapsing the child's registry, when older versions and
//! their individual tags are still available.

use crate::{
    Context,
    auth::{Access, AuthChecks},
    providers::Namespace,
    transforms::{Transforms, VersionCandidate},
    visibility::Rules,
};
use std::{collections::HashMap, sync::Arc};

#[derive(Debug)]
pub(crate) struct Mount {
    namespace: Option<Namespace>,
    tool_names: Arc<HashMap<String, String>>,
    transforms: Transforms,
    visibility: Rules,
    layers: Vec<AuthChecks>,
    parent: Option<Arc<Self>>,
}

impl Mount {
    pub(crate) fn through(
        ctx: &Context,
        namespace: Option<Namespace>,
        tool_names: &Arc<HashMap<String, String>>,
        rules: Rules,
    ) -> Option<Arc<Self>> {
        let layers = ctx.server().read().middleware.auth_checks();
        (rules.active() || !layers.is_empty() || ctx.version_mount.is_some()).then(|| {
            Arc::new(Self {
                namespace,
                tool_names: tool_names.clone(),
                transforms: ctx.server().transforms(),
                visibility: rules,
                layers,
                parent: ctx.version_mount.clone(),
            })
        })
    }

    /// Check the name and tags at each mount. A transform may replace
    /// either, so the source checks still apply before projecting upward.
    pub(super) fn authorized(&self, access: &Access, candidate: &mut VersionCandidate) -> bool {
        candidate
            .0
            .mounted(self.namespace.as_ref(), &self.tool_names);
        let passes = |item: &VersionCandidate| {
            self.layers
                .iter()
                .all(|checks| access.allows(checks, item.0.component()))
        };
        if !passes(candidate) {
            return false;
        }
        for transform in self.transforms.list() {
            transform.project_version(candidate);
        }
        (self.transforms.is_empty() || passes(candidate))
            && self
                .parent
                .as_ref()
                .is_none_or(|parent| parent.authorized(access, candidate))
    }

    pub(super) fn allows(&self, candidate: &mut VersionCandidate) -> bool {
        candidate
            .0
            .mounted(self.namespace.as_ref(), &self.tool_names);
        self.visibility.project(candidate, &self.transforms, None)
            && self
                .parent
                .as_ref()
                .is_none_or(|parent| parent.allows(candidate))
    }
}
