//! Where a server gets skills from besides `FastMCP::skill`: a
//! [`SkillSource`] returns the skills it serves now, on every request that
//! needs them.

use std::{collections::BTreeMap, fmt, future::Future, sync::Arc};

use futures::{FutureExt, future::BoxFuture};

use super::{Skill, SkillError, validate_path};
use crate::Context;

/// The error a [`SkillSource`] returns when it cannot load its skills.
pub type LoadError = Box<dyn std::error::Error + Send + Sync>;

/// The skills a source serves, keyed by the slash-separated path each is
/// served under.
pub(crate) type Skills = BTreeMap<String, Skill>;

/// A set of skills that can change while the server runs.
///
/// A source returns its skills keyed by the slash-separated path each is
/// served under, as in `ops/deploy` for the skill named `deploy` at
/// `skill://ops/deploy/`.  The last segment of a path is the skill's name,
/// and no path lies inside another, because a skill's folder holds
/// everything below it.  The server checks both rules each time it calls
/// [`skills`](Self::skills).
///
/// The server calls `skills` once for each request that needs the skills
/// (`skills/list`, `skills/get`, `resources/list`, `resources/directory/read`,
/// and a `resources/read` of a `skill://` URI), so a source can return
/// different skills over time.  It is called with the request's
/// [`Context`], so a source can serve each caller its own skills.
/// Register one with [`FastMCP::skill_source`](crate::FastMCP::skill_source).
pub trait SkillSource: Send + Sync + 'static {
    /// The skills this source serves now.
    ///
    /// # Errors
    ///
    /// Returns the error that keeps the source from loading its skills.
    /// The server logs it and leaves the source's skills out of lists; a
    /// read of a `skill://` URI that nothing else serves fails with it.
    fn skills(&self, ctx: Context) -> impl Future<Output = Result<Skills, LoadError>> + Send;
}

/// The object-safe form of [`SkillSource`] that the server stores.
pub(crate) trait DynSkillSource: Send + Sync {
    fn skills(&self, ctx: Context) -> BoxFuture<'_, Result<Skills, LoadError>>;
}

impl<S: SkillSource> DynSkillSource for S {
    fn skills(&self, ctx: Context) -> BoxFuture<'_, Result<Skills, LoadError>> {
        SkillSource::skills(self, ctx).boxed()
    }
}

/// A [`SkillSource`] held by the server.
#[derive(Clone)]
pub(crate) struct Source(pub(crate) Arc<dyn DynSkillSource>);

impl fmt::Debug for Source {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Source")
    }
}

/// A [`SkillSource`] that serves what its loader returns.  The loader is a
/// function from the request's [`Context`] to a future of the skills, keyed
/// as [`SkillSource::skills`] describes, so it can read a database or an
/// object store and return what is there now.
///
/// ```
/// use std::collections::BTreeMap;
///
/// use fastmcp::{FastMCP, skills::{Skill, SkillCatalogProvider}};
///
/// let provider = SkillCatalogProvider::new(|_ctx| async {
///     let runbook = Skill::new("runbook", "Handle an incident.", "Page the on-call.\n")?;
///     Ok(BTreeMap::from([("ops/runbook".to_owned(), runbook)]))
/// });
/// let server = FastMCP::new("acme").skill_source(provider);
/// ```
pub struct SkillCatalogProvider<F> {
    load: F,
}

impl<F> fmt::Debug for SkillCatalogProvider<F> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("SkillCatalogProvider")
    }
}

impl<F, Fut> SkillCatalogProvider<F>
where
    F: Fn(Context) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<Skills, LoadError>> + Send + 'static,
{
    /// A source that serves what `load` returns on each request.
    pub fn new(load: F) -> Self {
        Self { load }
    }
}

impl<F, Fut> SkillSource for SkillCatalogProvider<F>
where
    F: Fn(Context) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<Skills, LoadError>> + Send + 'static,
{
    fn skills(&self, ctx: Context) -> impl Future<Output = Result<Skills, LoadError>> + Send {
        (self.load)(ctx)
    }
}

/// Checks the paths of a source's skills: each is a relative POSIX path
/// whose last segment is its skill's name, and none is inside another.
pub(crate) fn validate(skills: &Skills) -> Result<(), SkillError> {
    for (path, skill) in skills {
        validate_path(path)?;
        let last = path.rsplit('/').next().unwrap_or(path);
        if last != skill.name() {
            return Err(SkillError::new(format!(
                "skill path {path:?} must end with the skill's name {:?}",
                skill.name()
            )));
        }
    }
    match skills.keys().find(|path| encloses_any(path, skills)) {
        Some(path) => Err(SkillError::new(format!(
            "skill path {path:?} is nested inside another skill"
        ))),
        None => Ok(()),
    }
}

/// Whether a skill is served at a folder above `path`.
fn encloses_any(path: &str, skills: &Skills) -> bool {
    path.match_indices('/')
        .any(|(index, _)| skills.contains_key(&path[..index]))
}

/// Whether `path` is the path of a skill in `skills`, or inside one, or
/// holds one.
pub(crate) fn overlaps(path: &str, skills: &Skills) -> bool {
    skills.contains_key(path)
        || encloses_any(path, skills)
        || skills
            .keys()
            .any(|other| other.starts_with(path) && other[path.len()..].starts_with('/'))
}

#[cfg(test)]
mod tests {
    use std::sync::Arc;

    use super::Source;
    use crate::skills::SkillsDirectoryProvider;

    #[test]
    fn a_source_names_its_type_in_debug_output() {
        let provider = SkillsDirectoryProvider::new(Vec::<&str>::new()).unwrap();

        assert_eq!(format!("{:?}", Source(Arc::new(provider))), "Source");
    }
}
