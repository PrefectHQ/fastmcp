//! [`OnDuplicate`]: what a server does with a component whose name or URI
//! is taken.

use crate::{Error, FastMCP, server::changes::Changed};

/// What a server does when a tool, resource, resource template, or prompt
/// is registered with the name or URI of one it already has, Python
/// `FastMCP`'s `on_duplicate`.  Set it with [`FastMCP::on_duplicate`]; it
/// applies to the components registered after it.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub enum OnDuplicate {
    /// Replace the earlier component and log a warning.  The default, as in
    /// Python.
    #[default]
    Warn,
    /// Replace the earlier component.
    Replace,
    /// Keep the earlier component and drop the new one.
    Ignore,
    /// Refuse the new component: [`ServerHandle::add_tool`] and the other
    /// `add_*` methods return [`Error::DuplicateComponent`], and a server
    /// whose builder registered a duplicate fails to serve with it.
    ///
    /// [`ServerHandle::add_tool`]: crate::ServerHandle::add_tool
    Error,
}

/// A registry's [`OnDuplicate`], and the first duplicate a builder
/// registered under [`OnDuplicate::Error`], which fails serving.
#[derive(Clone, Debug, Default)]
pub(crate) struct Duplicates {
    pub(crate) policy: OnDuplicate,
    refused: Option<(&'static str, String)>,
}

impl Duplicates {
    /// Whether a new `kind` at `key`, which is taken, replaces the old one.
    /// Under [`OnDuplicate::Error`] it does not, and the first such key is
    /// kept for [`refused`](Self::refused).
    pub(crate) fn replaces(&mut self, kind: &'static str, key: &str) -> bool {
        match self.policy {
            OnDuplicate::Warn => {
                match kind {
                    "tool" => tracing::warn!(tool = key, "replacing a tool registered earlier"),
                    "resource" => {
                        tracing::warn!(uri = key, "replacing a resource registered earlier");
                    }
                    _ => tracing::warn!(prompt = key, "replacing a prompt registered earlier"),
                }
                true
            }
            OnDuplicate::Replace => true,
            OnDuplicate::Ignore => false,
            OnDuplicate::Error => {
                self.refused.get_or_insert_with(|| (kind, key.to_owned()));
                false
            }
        }
    }

    /// The error for a new `kind` at `key` when the key is `taken` and the
    /// policy refuses duplicates.
    pub(crate) fn check(&self, kind: &'static str, key: &str, taken: bool) -> Result<(), Error> {
        if taken && self.policy == OnDuplicate::Error {
            return Err(duplicate(kind, key));
        }
        Ok(())
    }

    /// The error for the first duplicate a builder registered under
    /// [`OnDuplicate::Error`].
    pub(crate) fn refused(&self) -> Result<(), Error> {
        self.refused
            .as_ref()
            .map_or(Ok(()), |(kind, key)| Err(duplicate(kind, key)))
    }
}

fn duplicate(kind: &'static str, key: &str) -> Error {
    Error::DuplicateComponent {
        kind,
        key: key.to_owned(),
    }
}

impl FastMCP {
    /// What the server does with a tool, resource, resource template, or
    /// prompt registered with the name or URI of one it has.  The default
    /// is [`OnDuplicate::Warn`].
    #[must_use]
    pub fn on_duplicate(self, policy: OnDuplicate) -> Self {
        self.handle().update(Changed::NONE, |components| {
            components.tools.duplicates.policy = policy;
            components.resources.duplicates.policy = policy;
            components.prompts.duplicates.policy = policy;
        });
        self
    }
}

/// The first duplicate a builder registered under [`OnDuplicate::Error`].
pub(crate) fn refused(components: &crate::server::handle::Components) -> Result<(), Error> {
    components.tools.duplicates.refused()?;
    components.resources.duplicates.refused()?;
    components.prompts.duplicates.refused()
}
