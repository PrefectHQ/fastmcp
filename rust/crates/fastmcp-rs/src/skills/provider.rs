//! Serving the skill folders below directories on disk.

use std::{
    path::{Path, PathBuf},
    sync::{
        Arc, PoisonError, RwLock,
        atomic::{AtomicU64, Ordering},
    },
};

use super::{LoadError, SkillError, SkillSource, scan::scan, source::Skills};
use crate::Context;

/// A [`SkillSource`] that serves every skill folder below one or more root
/// directories.
///
/// A folder that holds a `SKILL.md` is a skill, and its subfolders belong
/// to it.  The skill is served at its path relative to its root, so
/// `root/ops/deploy/SKILL.md` is at `skill://ops/deploy/SKILL.md`.  The
/// rules are those of Python `FastMCP`:
///
/// - Each folder must be a valid skill whose name equals the `name` in its
///   `SKILL.md`.  [`build`](SkillsDirectoryProviderBuilder::build) fails
///   with an error that names every folder that is not, so a server never
///   starts with skills missing.
/// - Hidden folders, such as `.git`, are skipped when looking for skills.
///   Inside a skill every file is part of it, hidden files included.
/// - A symbolic link is followed only when it points at a skill folder, and
///   a symbolic link inside a skill is an error, so no file outside the
///   skill's folder is served.
/// - When a path is below more than one root, the first root wins.  A root
///   that does not exist holds no skills, and a leading `~` is the home
///   directory.
///
/// The folders are read when the provider is built.
/// [`reload_on_request`](SkillsDirectoryProviderBuilder::reload_on_request)
/// reads them again on each request, to follow edits as you make them; when
/// that read finds an invalid folder, the provider logs the error and keeps
/// serving the last valid skills.  [`reload`](Self::reload) reads them
/// again on demand.  A clone is the same provider, so keep one to reload
/// after the other is registered with
/// [`FastMCP::skill_source`](crate::FastMCP::skill_source).
///
/// ```no_run
/// use fastmcp::{FastMCP, skills::SkillsDirectoryProvider};
///
/// # async fn run() -> Result<(), Box<dyn std::error::Error>> {
/// let provider = SkillsDirectoryProvider::new(["/etc/acme/skills", "~/.acme/skills"])?;
/// let server = FastMCP::new("acme").skill_source(provider.clone());
///
/// provider.reload().await?;
/// # Ok(())
/// # }
/// ```
#[derive(Clone, Debug)]
pub struct SkillsDirectoryProvider {
    inner: Arc<Inner>,
}

#[derive(Debug)]
struct Inner {
    roots: Vec<PathBuf>,
    reload_on_request: bool,
    skip_invalid: bool,
    current: RwLock<Arc<Skills>>,
    /// Held for the length of a scan, so scans never overlap and a scan
    /// that started earlier can never store its result after a later one.
    scanning: tokio::sync::Mutex<()>,
    /// How many scans have started since the provider was built.  A request
    /// that waited for the lock and finds a scan started after it arrived,
    /// which has finished, reads that scan's result instead of scanning
    /// again.
    started: AtomicU64,
    #[cfg(test)]
    probe: probe::Scans,
}

impl SkillsDirectoryProvider {
    /// A provider of the skills below `roots`, read once.
    ///
    /// # Errors
    ///
    /// Returns an error that names every folder that is not a valid skill,
    /// or when a root starts with `~` and there is no home directory.
    pub fn new(
        roots: impl IntoIterator<Item = impl Into<PathBuf>>,
    ) -> Result<SkillsDirectoryProvider, SkillError> {
        Self::builder(roots).build()
    }

    /// A builder for a provider of the skills below `roots`.
    pub fn builder(
        roots: impl IntoIterator<Item = impl Into<PathBuf>>,
    ) -> SkillsDirectoryProviderBuilder {
        SkillsDirectoryProviderBuilder {
            roots: roots.into_iter().map(Into::into).collect(),
            reload_on_request: false,
            skip_invalid: false,
        }
    }

    /// Reads the folders again.  The provider serves what it finds from
    /// then on.
    ///
    /// # Errors
    ///
    /// Returns an error that names every folder that is not a valid skill,
    /// and keeps the skills read before.  A provider that skips invalid
    /// folders has no such error.
    pub async fn reload(&self) -> Result<(), SkillError> {
        let _scanning = self.inner.scanning.lock().await;
        self.scan().await
    }

    /// The reload that `reload_on_request` runs before each request.  Of the
    /// requests that arrive while a scan runs, one scans again and the rest
    /// share its result, so a burst of requests costs two scans and not one
    /// for each.
    async fn refresh(&self) -> Result<(), SkillError> {
        let arrived = self.inner.started.load(Ordering::Acquire);
        let _scanning = self.inner.scanning.lock().await;
        if self.inner.started.load(Ordering::Acquire) > arrived {
            return Ok(());
        }
        self.scan().await
    }

    /// Scans on a blocking thread.  The caller holds the scanning lock.
    async fn scan(&self) -> Result<(), SkillError> {
        self.inner.started.fetch_add(1, Ordering::AcqRel);
        let inner = Arc::clone(&self.inner);
        tokio::task::spawn_blocking(move || inner.read()).await?
    }
}

impl Inner {
    fn read(&self) -> Result<(), SkillError> {
        #[cfg(test)]
        let _counted = self.probe.enter();
        let scan = scan(&self.roots);
        let skills = if self.skip_invalid {
            scan.lenient()
        } else {
            scan.strict()?
        };
        *self.current.write().unwrap_or_else(PoisonError::into_inner) = Arc::new(skills);
        Ok(())
    }
}

#[cfg(test)]
impl SkillsDirectoryProviderBuilder {
    pub(super) fn roots(&self) -> &[PathBuf] {
        &self.roots
    }
}

impl SkillSource for SkillsDirectoryProvider {
    async fn skills(&self, _ctx: Context) -> Result<Skills, LoadError> {
        if self.inner.reload_on_request
            && let Err(error) = self.refresh().await
        {
            tracing::error!(%error, "keeping the last valid skills");
        }
        let current = self
            .inner
            .current
            .read()
            .unwrap_or_else(PoisonError::into_inner);
        Ok(Skills::clone(&current))
    }
}

/// Builds a [`SkillsDirectoryProvider`].
#[derive(Clone, Debug)]
#[must_use]
pub struct SkillsDirectoryProviderBuilder {
    roots: Vec<PathBuf>,
    reload_on_request: bool,
    skip_invalid: bool,
}

impl SkillsDirectoryProviderBuilder {
    /// Reads the folders again on every request that needs the skills,
    /// instead of once.
    pub fn reload_on_request(mut self) -> Self {
        self.reload_on_request = true;
        self
    }

    /// Logs a folder that is not a valid skill and serves the others,
    /// instead of failing.  The providers for coding assistants do this,
    /// because other tools share their directories.
    pub fn skip_invalid(mut self) -> Self {
        self.skip_invalid = true;
        self
    }

    /// Reads the folders and returns the provider.  This reads the disk on
    /// the calling thread.
    ///
    /// # Errors
    ///
    /// Returns an error that names every folder that is not a valid skill,
    /// unless [`skip_invalid`](Self::skip_invalid) was set, or when a root
    /// starts with `~` and there is no home directory.
    pub fn build(self) -> Result<SkillsDirectoryProvider, SkillError> {
        self.build_with_home(std::env::home_dir().as_deref())
    }

    fn build_with_home(self, home: Option<&Path>) -> Result<SkillsDirectoryProvider, SkillError> {
        let roots = self
            .roots
            .iter()
            .map(|root| expand_home(root, home))
            .collect::<Result<Vec<_>, _>>()?;
        let inner = Inner {
            roots,
            reload_on_request: self.reload_on_request,
            skip_invalid: self.skip_invalid,
            current: RwLock::default(),
            scanning: tokio::sync::Mutex::default(),
            started: AtomicU64::new(0),
            #[cfg(test)]
            probe: probe::Scans::default(),
        };
        inner.read()?;
        Ok(SkillsDirectoryProvider {
            inner: Arc::new(inner),
        })
    }
}

/// `root` with a leading `~` replaced by `home`, made absolute.  The home
/// directory is `$HOME`, or the account's when that is unset, as Python's
/// `Path.home()` finds it.
fn expand_home(root: &Path, home: Option<&Path>) -> Result<PathBuf, SkillError> {
    let expanded = match (root.strip_prefix("~"), home) {
        (Ok(rest), Some(home)) => home.join(rest),
        (Ok(_), None) => {
            return Err(SkillError::new(
                "cannot find the home directory that ~ names",
            ));
        }
        (Err(_), _) => root.to_owned(),
    };
    Ok(std::path::absolute(expanded)?)
}

#[cfg(test)]
mod probe;
#[cfg(test)]
mod tests;
