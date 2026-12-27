//! Ordering and range constraints for `FastMCP` component versions.

use std::cmp::Ordering;

use serde::{Deserialize, Serialize};

mod filter;
mod mount;
pub(crate) use mount::Mount;
mod pep440;
mod provided;
mod registry;
pub(crate) use provided::{advertised, provided, provider_list};

pub use filter::VersionFilter;
pub(crate) use registry::{Entry, metadata, remove, selected};

#[derive(PartialEq, Eq, PartialOrd, Ord)]
enum Key<'a> {
    Release(pep440::Version<'a>),
    Label(&'a str),
}

fn key(version: &str) -> Key<'_> {
    // FastMCP strips all leading lowercase v's before parsing, but keeps
    // the original spelling of a label that does not parse.
    pep440::parse(version.trim_start_matches('v')).map_or(Key::Label(version), Key::Release)
}

/// Compares versions in Python `FastMCP` order. Unversioned components
/// (`None`) sort first, then PEP 440 releases, then labels in text order.
/// Equivalent spellings such as `v1` and `1.0` compare equal.
pub fn compare_versions(a: Option<&str>, b: Option<&str>) -> Ordering {
    a.map(key).cmp(&b.map(key))
}

/// Returns a key for selecting the newest component. Equivalent versions
/// sort by their original spelling so registration order cannot break a tie.
pub fn version_sort_key(version: Option<&str>) -> impl Ord + '_ {
    (version.map(key), version)
}

/// An exact version or a half-open range of component versions. The
/// default accepts every version. Matching uses [`compare_versions`].
#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct VersionSpec {
    /// Inclusive lower bound.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gte: Option<String>,
    /// Exclusive upper bound.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub lt: Option<String>,
    /// Exact version, taking precedence over both bounds.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub eq: Option<String>,
}

impl VersionSpec {
    /// Selects a single version, including equivalent spellings.
    pub fn exact(version: impl Into<String>) -> Self {
        Self {
            eq: Some(version.into()),
            ..Self::default()
        }
    }

    /// Sets the inclusive lower bound.
    #[must_use]
    pub fn gte(mut self, version: impl Into<String>) -> Self {
        self.gte = Some(version.into());
        self
    }

    /// Sets the exclusive upper bound.
    #[must_use]
    pub fn lt(mut self, version: impl Into<String>) -> Self {
        self.lt = Some(version.into());
        self
    }

    /// Returns whether the version is in the range. Retrieval accepts
    /// unversioned components even when no version satisfies the spec.
    pub fn matches(&self, version: Option<&str>) -> bool {
        version.is_none() || self.matches_versioned(version)
    }

    /// Like [`Self::matches`], but excludes unversioned components so that
    /// a version-specific rule leaves them alone.
    pub fn matches_versioned(&self, version: Option<&str>) -> bool {
        let Some(version) = version else { return false };
        let candidate = key(version);
        if let Some(exact) = &self.eq {
            return candidate == key(exact);
        }
        self.gte
            .as_ref()
            .is_none_or(|lower| candidate >= key(lower))
            && self.lt.as_ref().is_none_or(|upper| candidate < key(upper))
    }

    /// Combines two constraints. Equivalent bounds keep the spelling from
    /// `self`. Disjoint specs match only unversioned components.
    #[must_use]
    pub fn intersect(&self, other: &Self) -> Self {
        match (&self.eq, &other.eq) {
            (Some(v), _) if other.matches(Some(v)) => self.clone(),
            (_, Some(v)) if self.matches(Some(v)) => other.clone(),
            // Equal inclusive and exclusive bounds express the empty
            // range without reserving any string as a special version.
            (Some(v), _) | (_, Some(v)) => Self::default().gte(v).lt(v),
            (None, None) => Self {
                gte: tighter(self.gte.as_deref(), other.gte.as_deref(), Ordering::Less),
                lt: tighter(self.lt.as_deref(), other.lt.as_deref(), Ordering::Greater),
                eq: None,
            },
        }
    }
}

fn tighter(a: Option<&str>, b: Option<&str>, looser: Ordering) -> Option<String> {
    match (a, b) {
        (Some(left), Some(right)) if key(left).cmp(&key(right)) == looser => b,
        _ => a.or(b),
    }
    .map(str::to_owned)
}
