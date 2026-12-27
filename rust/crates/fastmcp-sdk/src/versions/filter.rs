//! Server-wide limits on the versions a server serves.

use super::VersionSpec;
use crate::{FastMCP, ServerHandle, server::changes::Changed};

/// Restricts the versions the server serves. A filter includes unversioned
/// components unless [`Self::exclude_unversioned`] is set.
#[derive(Clone, Debug)]
pub struct VersionFilter {
    spec: VersionSpec,
    exclude_unversioned: bool,
}

impl VersionFilter {
    /// Serves only versions that match `spec`, plus unversioned components.
    pub fn new(spec: VersionSpec) -> Self {
        Self {
            spec,
            exclude_unversioned: false,
        }
    }

    /// Excludes components that have no version.
    #[must_use]
    pub fn exclude_unversioned(mut self) -> Self {
        self.exclude_unversioned = true;
        self
    }

    pub(crate) fn allows(&self, version: Option<&str>) -> bool {
        if self.exclude_unversioned {
            self.spec.matches_versioned(version)
        } else {
            self.spec.matches(version)
        }
    }
}

impl FastMCP {
    /// Adds a filter to the server's own registrations. All filters apply.
    #[must_use]
    pub fn version_filter(self, filter: VersionFilter) -> Self {
        self.handle().add_version_filter(filter);
        self
    }
}

impl ServerHandle {
    /// Adds a filter to the server's registrations and tells listening
    /// clients to refresh their lists.
    pub fn add_version_filter(&self, filter: VersionFilter) {
        self.update(Changed::ALL, |components| {
            components.version_filters.push(filter);
        });
    }
}
