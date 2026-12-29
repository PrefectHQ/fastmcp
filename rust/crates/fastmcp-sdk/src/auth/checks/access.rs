//! What one request's caller may see, from its token and its transport.

use super::{AuthChecks, AuthContext, Component, run_auth_checks};
use crate::{AccessToken, Context};

/// Marks a request that came over stdio, where every check passes, as in
/// Python: the spec gives stdio no bearer token, and the process at the
/// other end is local.  The dispatcher inserts it into the request's
/// context; code outside the crate cannot name it, so it cannot forge it.
#[derive(Clone, Copy, Debug)]
pub(crate) struct OverStdio;

/// The caller of one request, for deciding which components it may see.
#[derive(Clone, Debug)]
pub(crate) struct Access {
    token: Option<AccessToken>,
    stdio: bool,
    pub(crate) task_version: Option<crate::context::TaskVersion>,
    pub(crate) requested: Option<crate::versions::VersionSpec>,
    pub(crate) version_target: Option<std::sync::Arc<str>>,
    pub(crate) version_mount: Option<std::sync::Arc<crate::versions::Mount>>,
    pub(crate) listing_rules: Option<crate::visibility::Rules>,
}

impl Access {
    /// The caller of the request of `ctx`.
    pub(crate) fn of(ctx: &Context) -> Self {
        let mut caller = Self::new(ctx.access_token(), ctx.get::<OverStdio>().is_some());
        caller.requested = ctx.requested_version();
        caller.task_version.clone_from(&ctx.task_version);
        caller.version_mount.clone_from(&ctx.version_mount);
        caller.version_target = ctx
            .dispatch
            .served
            .as_ref()
            .map(|(served, _)| served.component().identity().2.into());
        caller
    }

    /// A live caller can span several mounts. Version selection depends
    /// on the path to this server, which only the local context knows.
    pub(crate) fn current(ctx: &Context) -> Option<Self> {
        let mut access = super::current_caller();
        if let Some(caller) = &mut access {
            caller.version_mount.clone_from(&ctx.version_mount);
            caller.version_target = ctx
                .dispatch
                .served
                .as_ref()
                .map(|(served, _)| served.component().identity().2.into());
        }
        access
    }

    /// During a listener's before/after comparison, choose versions under
    /// the same rules as the rest of the list. Calls always use live rules.
    pub(crate) fn listing(ctx: &Context) -> Self {
        let mut caller = Self::of(ctx);
        caller.listing_rules = Some(ctx.listing_visibility());
        caller
    }

    /// The caller who holds `token`, or no token, over stdio or not.
    pub(crate) fn new(token: Option<AccessToken>, stdio: bool) -> Self {
        Self {
            token,
            stdio,
            requested: None,
            listing_rules: None,
            version_mount: None,
            version_target: None,
            task_version: None,
        }
    }

    /// Whether checks apply to this caller at all: not over stdio.
    pub(crate) fn checked(&self) -> bool {
        !self.stdio
    }

    pub(crate) fn token(&self) -> Option<&AccessToken> {
        self.token.as_ref()
    }

    /// Whether `checks` allow this caller to see `component`.  A check's
    /// own denial message counts as a denial.
    pub(crate) fn allows(&self, checks: &AuthChecks, component: Component<'_>) -> bool {
        if !self.checked() || checks.is_empty() {
            return true;
        }
        let ctx = AuthContext::new(self.token(), component);
        run_auth_checks(checks, &ctx).unwrap_or(false)
    }
}
