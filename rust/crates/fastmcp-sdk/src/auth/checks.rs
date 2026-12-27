//! Auth checks: which components a caller may see and use, decided from its
//! verified token, as Python `FastMCP`'s `fastmcp.utilities.authorization`
//! decides it.
//!
//! A check gets an [`AuthContext`], the caller's token and the component,
//! and allows or denies.  Give a component checks with its `auth` builder
//! method, such as [`Tool::auth`], or every component with
//! [`AuthMiddleware`].

mod access;
mod caller;
mod header;
mod injection;
mod listen;
mod middleware;

use std::{collections::BTreeSet, fmt, panic::AssertUnwindSafe, sync::Arc};

use serde_json::Value;

pub(crate) use self::access::{Access, OverStdio};
#[cfg(feature = "http-server")]
pub(crate) use self::caller::with_caller_calling;
pub(crate) use self::caller::{current_caller, with_caller};
pub(crate) use self::header::caller_tool;
pub(crate) use self::injection::injected_access;
pub(crate) use self::listen::{Guarded, Listener, Listing, Touched};
pub use self::middleware::AuthMiddleware;
use crate::{
    AccessToken,
    prompts::Prompt,
    protocol::{self, JsonObject},
    resources::Resource,
    tools::Tool,
};

/// The component a check decides about, as clients list it.
#[derive(Clone, Copy, Debug)]
#[non_exhaustive]
pub enum Component<'a> {
    /// A tool.
    Tool(&'a protocol::Tool),
    /// A resource at a fixed URI.
    Resource(&'a protocol::Resource),
    /// A resource template.
    ResourceTemplate(&'a protocol::ResourceTemplate),
    /// A prompt.
    Prompt(&'a protocol::Prompt),
}

impl<'a> Component<'a> {
    /// The component's `_meta`.
    pub fn meta(&self) -> Option<&'a protocol::MetaObject> {
        match *self {
            Self::Tool(tool) => tool.meta.as_ref(),
            Self::Resource(resource) => resource.meta.as_ref(),
            Self::ResourceTemplate(template) => template.meta.as_ref(),
            Self::Prompt(prompt) => prompt.meta.as_ref(),
        }
    }

    /// The component's tags, which its `tags` builder method set and
    /// clients see in `_meta.fastmcp.tags`.
    pub fn tags(&self) -> Vec<&'a str> {
        let tags = self.meta().and_then(|meta| meta.0.get("fastmcp"));
        let tags = tags.and_then(|fastmcp| fastmcp.get("tags"));
        let tags = tags.and_then(Value::as_array).map(Vec::as_slice);
        tags.unwrap_or_default()
            .iter()
            .filter_map(Value::as_str)
            .collect()
    }

    fn has_tag(&self, tag: &str) -> bool {
        self.tags().contains(&tag)
    }
}

/// What an [`AuthCheck`] decides on: the caller's verified token and the
/// component it wants to see or use.  It is Python `FastMCP`'s
/// `AuthContext`.
#[derive(Clone, Copy, Debug)]
#[non_exhaustive]
pub struct AuthContext<'a> {
    /// The request's verified token, or `None` when it has none: in
    /// memory, and on a server without [`FastMCP::auth`](crate::FastMCP::auth).
    pub token: Option<&'a AccessToken>,
    /// The component, as clients list it.
    pub component: Component<'a>,
}

impl<'a> AuthContext<'a> {
    /// The context for `token` and `component`.
    pub fn new(token: Option<&'a AccessToken>, component: Component<'a>) -> Self {
        Self { token, component }
    }
}

/// A denial with a message for the caller.  A check returns one to say why
/// it denies, and [`AuthMiddleware`] sends the message to the client, even
/// when the server masks error details.  It is Python `FastMCP`'s
/// `AuthorizationError`.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{message}")]
pub struct AuthorizationError {
    message: String,
}

impl AuthorizationError {
    /// A denial that tells the caller `message`.
    pub fn new(message: impl Into<String>) -> Self {
        Self {
            message: message.into(),
        }
    }
}

/// The denial [`AuthMiddleware`] sends when the caller's token lacks scopes
/// and no other check denied it.  It names only the scopes the token lacks,
/// every one the caller needs, so one re-authorization that adds them
/// succeeds.  It is Python `FastMCP`'s `InsufficientScopeError`.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{message}")]
pub struct InsufficientScopeError {
    required_scopes: Vec<String>,
    message: String,
}

impl InsufficientScopeError {
    /// A denial for lacking `required_scopes`, with a message that names
    /// them.
    pub fn new(required_scopes: Vec<String>) -> Self {
        let named = if required_scopes.is_empty() {
            "(unknown)".to_owned()
        } else {
            required_scopes.join(", ")
        };
        Self {
            message: format!("Insufficient scope. Required: {named}"),
            required_scopes,
        }
    }

    /// The same denial with `message` instead of the default one.
    #[must_use]
    pub fn with_message(self, message: impl Into<String>) -> Self {
        Self {
            message: message.into(),
            ..self
        }
    }

    /// The scopes the token lacks.
    pub fn required_scopes(&self) -> &[String] {
        &self.required_scopes
    }
}

/// What a check written as a function returns: `bool`, or a
/// `Result<bool, AuthorizationError>` to deny with a message.
pub trait CheckOutcome {
    /// Whether the check allows, or the denial it gives.
    ///
    /// # Errors
    ///
    /// The [`AuthorizationError`] the check denies with.
    fn into_outcome(self) -> Result<bool, AuthorizationError>;
}

impl CheckOutcome for bool {
    fn into_outcome(self) -> Result<bool, AuthorizationError> {
        Ok(self)
    }
}

impl CheckOutcome for Result<bool, AuthorizationError> {
    fn into_outcome(self) -> Result<bool, AuthorizationError> {
        self
    }
}

type CheckFn = dyn Fn(&AuthContext<'_>) -> Result<bool, AuthorizationError> + Send + Sync;

/// A check that decides whether a caller may see and use a component.  It
/// is Python `FastMCP`'s `AuthCheck`.
///
/// [`require_scopes`], [`require_roles`], and [`restrict_tag`] are the
/// built-in checks, and [`AuthCheck::new`] makes one from a function.  A
/// check is cheap to clone.
#[derive(Clone)]
pub struct AuthCheck(Rule);

#[derive(Clone)]
enum Rule {
    /// The token holds every scope.
    Scopes(Arc<BTreeSet<String>>),
    /// A component without the tag, or a token that holds every scope.
    Tag(Arc<str>, Arc<BTreeSet<String>>),
    /// Anything else, which names no scope when it denies.
    Opaque(Arc<CheckFn>),
}

impl fmt::Debug for AuthCheck {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match &self.0 {
            Rule::Scopes(scopes) => f.debug_tuple("RequireScopes").field(scopes).finish(),
            Rule::Tag(tag, scopes) => f
                .debug_tuple("RestrictTag")
                .field(tag)
                .field(scopes)
                .finish(),
            Rule::Opaque(_) => f.debug_tuple("AuthCheck").finish_non_exhaustive(),
        }
    }
}

impl AuthCheck {
    /// A check that calls `check`, which returns whether it allows, or an
    /// [`AuthorizationError`] to deny with a message the client sees.
    ///
    /// A panic in `check` is a bug in the check: the server logs it and
    /// denies, so a broken check fails closed.
    pub fn new<F, R>(check: F) -> Self
    where
        F: Fn(&AuthContext<'_>) -> R + Send + Sync + 'static,
        R: CheckOutcome,
    {
        Self(Rule::Opaque(Arc::new(move |ctx| check(ctx).into_outcome())))
    }

    /// Whether the check allows the caller of `ctx`.  A panic in a check
    /// of [`AuthCheck::new`] is logged and denies.
    fn evaluate(&self, ctx: &AuthContext<'_>) -> Result<bool, AuthorizationError> {
        crate::middleware::prevent_caching();
        match &self.0 {
            Rule::Scopes(scopes) => Ok(ctx.token.is_some_and(|token| holds(token, scopes))),
            Rule::Tag(tag, scopes) => {
                Ok(!ctx.component.has_tag(tag)
                    || ctx.token.is_some_and(|token| holds(token, scopes)))
            }
            Rule::Opaque(check) => {
                let outcome = std::panic::catch_unwind(AssertUnwindSafe(|| check(ctx)));
                outcome.unwrap_or_else(|_| {
                    tracing::warn!("an auth check panicked, so it denies");
                    Ok(false)
                })
            }
        }
    }

    /// The scopes this check requires that the token lacks, or `None` for
    /// a check that is not about scopes.  It is empty without a token,
    /// because a missing token is an authentication problem, not a scope
    /// shortfall (RFC 6750 section 3.1).
    fn missing_scopes(&self, ctx: &AuthContext<'_>) -> Option<BTreeSet<String>> {
        let required = match &self.0 {
            Rule::Scopes(scopes) => scopes,
            Rule::Tag(tag, scopes) if ctx.component.has_tag(tag) => scopes,
            Rule::Tag(..) => return Some(BTreeSet::new()),
            Rule::Opaque(_) => return None,
        };
        let Some(token) = ctx.token else {
            return Some(BTreeSet::new());
        };
        let lacking = required.iter().filter(|s| !token.scopes.contains(s));
        Some(lacking.cloned().collect())
    }
}

fn holds(token: &AccessToken, scopes: &BTreeSet<String>) -> bool {
    scopes.iter().all(|scope| token.scopes.contains(scope))
}

/// A check that allows a token holding every one of `scopes`, and denies a
/// request without a token.  It is Python `FastMCP`'s `require_scopes`.
pub fn require_scopes<S: Into<String>>(scopes: impl IntoIterator<Item = S>) -> AuthCheck {
    AuthCheck(Rule::Scopes(Arc::new(
        scopes.into_iter().map(Into::into).collect(),
    )))
}

/// A check that allows every component without `tag`, and one with it only
/// for a token holding every one of `scopes`.  It is Python `FastMCP`'s
/// `restrict_tag`.
pub fn restrict_tag<S: Into<String>>(
    tag: impl Into<String>,
    scopes: impl IntoIterator<Item = S>,
) -> AuthCheck {
    let scopes = scopes.into_iter().map(Into::into).collect();
    AuthCheck(Rule::Tag(tag.into().into(), Arc::new(scopes)))
}

/// A check that allows a token holding every one of `roles`, and denies a
/// request without a token.  It is Python `FastMCP`'s `require_roles`.
///
/// Roles are not part of OAuth or OIDC, so each identity provider puts
/// them in a different claim: `realm_access.roles` on Keycloak, `roles` on
/// Microsoft Entra, `cognito:groups` on AWS Cognito.  `extract` finds them
/// in the token's claims: a string is one role, and an array holds one
/// role in each string.  When it returns `None`, anything else, or panics,
/// the token holds no roles.
///
/// A role denial names no scope, because OAuth cannot request a role.
///
/// # Panics
///
/// When `roles` is empty, because such a check would allow every
/// authenticated caller, which is more likely a mistake than the intent.
pub fn require_roles<S, F>(roles: impl IntoIterator<Item = S>, extract: F) -> AuthCheck
where
    S: Into<String>,
    F: for<'c> Fn(&'c JsonObject) -> Option<&'c Value> + Send + Sync + 'static,
{
    let roles: BTreeSet<String> = roles.into_iter().map(Into::into).collect();
    assert!(
        !roles.is_empty(),
        "require_roles needs at least one role; a check with no roles would allow any authenticated caller"
    );
    roles_check(roles, Box::new(extract))
}

/// Reads the roles of a token's claims.
type ExtractRoles = Box<dyn for<'c> Fn(&'c JsonObject) -> Option<&'c Value> + Send + Sync>;

/// The check of [`require_roles`].  It takes the extractor boxed, so that
/// the check is one function whatever the extractor's type.
fn roles_check(roles: BTreeSet<String>, extract: ExtractRoles) -> AuthCheck {
    AuthCheck::new(move |ctx: &AuthContext<'_>| {
        let Some(token) = ctx.token else {
            return false;
        };
        let held = held_roles(extract(&token.claims));
        roles.iter().all(|role| held.contains(&role.as_str()))
    })
}

/// The roles in a claim: a string names one role, not the characters in
/// it, and an array names one in each string it holds.
fn held_roles(claim: Option<&Value>) -> Vec<&str> {
    match claim {
        Some(Value::String(role)) => vec![role],
        Some(Value::Array(roles)) => roles.iter().filter_map(Value::as_str).collect(),
        _ => Vec::new(),
    }
}

/// The checks a request must all pass, from one [`AuthCheck`], a `Vec`, or
/// an array of them.
#[derive(Clone, Debug, Default)]
pub struct AuthChecks(Vec<AuthCheck>);

impl AuthChecks {
    /// Whether there are no checks, which allows every request.
    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    fn extend(&mut self, more: AuthChecks) {
        self.0.extend(more.0);
    }
}

impl From<AuthCheck> for AuthChecks {
    fn from(check: AuthCheck) -> Self {
        Self(vec![check])
    }
}

impl From<Vec<AuthCheck>> for AuthChecks {
    fn from(checks: Vec<AuthCheck>) -> Self {
        Self(checks)
    }
}

impl<const N: usize> From<[AuthCheck; N]> for AuthChecks {
    fn from(checks: [AuthCheck; N]) -> Self {
        Self(checks.into())
    }
}

/// Runs `checks` in order and says whether they all allow, stopping at the
/// first that does not.  No checks allow.  It is Python `FastMCP`'s
/// `run_auth_checks`.
///
/// # Errors
///
/// The [`AuthorizationError`] a check denied with.
pub fn run_auth_checks(
    checks: &AuthChecks,
    ctx: &AuthContext<'_>,
) -> Result<bool, AuthorizationError> {
    for check in &checks.0 {
        if !check.evaluate(ctx)? {
            return Ok(false);
        }
    }
    Ok(true)
}

/// Runs every check, and on a denial says whether it is a scope shortfall:
/// it returns the scopes the token lacks only when every check that is not
/// about scopes allowed, so a denial for another reason, such as a tenant
/// policy, never names a scope.  The scopes are the union over every scope
/// check, so one re-authorization covers them all.  It is Python
/// `FastMCP`'s `run_auth_checks_with_shortfall`.
fn run_with_shortfall(
    checks: &AuthChecks,
    ctx: &AuthContext<'_>,
) -> Result<Shortfall, AuthorizationError> {
    let mut short = false;
    for check in &checks.0 {
        if check.evaluate(ctx)? {
            continue;
        }
        if check.missing_scopes(ctx).is_none() {
            return Ok(Shortfall::Denied);
        }
        short = true;
    }
    if !short {
        return Ok(Shortfall::Allowed);
    }
    // Every opaque check allowed, so naming the scopes is safe, and a
    // scope check that allowed lacks nothing.
    let missing = checks
        .0
        .iter()
        .filter_map(|check| check.missing_scopes(ctx));
    let missing: BTreeSet<String> = missing.flatten().collect();
    Ok(if missing.is_empty() {
        Shortfall::Denied
    } else {
        Shortfall::Scopes(missing)
    })
}

/// The scopes `checks` require that the token lacks, without running any
/// check, or `None` when one is not about scopes, because its verdict is
/// unknown and the scopes beside it must not be named.  It is Python
/// `FastMCP`'s `scope_requirements`.
fn scope_requirements(checks: &AuthChecks, ctx: &AuthContext<'_>) -> Option<BTreeSet<String>> {
    let mut missing = BTreeSet::new();
    for check in &checks.0 {
        missing.extend(check.missing_scopes(ctx)?);
    }
    Some(missing)
}

/// The outcome of [`run_with_shortfall`].
#[derive(Debug, PartialEq, Eq)]
enum Shortfall {
    Allowed,
    /// Denied for a reason that names no scope.
    Denied,
    /// Denied only for lacking these scopes.
    Scopes(BTreeSet<String>),
}

impl Tool {
    /// Adds checks that a request must all pass to see or use the tool, as
    /// Python `FastMCP`'s `auth=` does.  A caller that fails them sees the
    /// server as if the tool were not registered: `tools/list` leaves it
    /// out, and a call answers as for an unknown tool.  Over stdio every
    /// check passes.
    #[must_use]
    pub fn auth(mut self, checks: impl Into<AuthChecks>) -> Tool {
        self.auth.extend(checks.into());
        self
    }
}

impl Resource {
    /// Adds checks that a request must all pass to see or read the resource
    /// or template, as Python `FastMCP`'s `auth=` does.  A caller that fails
    /// them sees the server as if it were not registered: the lists leave
    /// it out, and a read of a URI it serves is answered by the next
    /// resource or template the caller may read that serves it, or as for
    /// an unknown URI.  Over stdio every check passes.
    #[must_use]
    pub fn auth(mut self, checks: impl Into<AuthChecks>) -> Resource {
        self.auth.extend(checks.into());
        self
    }
}

impl Prompt {
    /// Adds checks that a request must all pass to see or get the prompt,
    /// as Python `FastMCP`'s `auth=` does.  A caller that fails them sees
    /// the server as if the prompt were not registered: `prompts/list`
    /// leaves it out, and a get answers as for an unknown prompt.  Over
    /// stdio every check passes.
    #[must_use]
    pub fn auth(mut self, checks: impl Into<AuthChecks>) -> Prompt {
        self.auth.extend(checks.into());
        self
    }
}

#[cfg(test)]
mod tests;
