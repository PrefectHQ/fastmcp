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
}

impl Access {
    /// The caller of the request of `ctx`.
    pub(crate) fn of(ctx: &Context) -> Self {
        Self::new(ctx.access_token(), ctx.get::<OverStdio>().is_some())
    }

    /// The caller who holds `token`, or no token, over stdio or not.
    pub(crate) fn new(token: Option<AccessToken>, stdio: bool) -> Self {
        Self { token, stdio }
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
