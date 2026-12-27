//! Auth checks of a tool that a [`ToolInjectionMiddleware`] injects.
//!
//! The server runs an injected tool where it would run a registered one, so
//! the same checks apply to it, as in Go: the tool's own checks hide it,
//! and every `AuthMiddleware` of the server may refuse it, wherever that
//! middleware sits next to the injector.  An `AuthMiddleware` added before
//! the injector sees the call first, so it asks the injectors which tool
//! the call reaches; one added after it never sees the call of a refused
//! tool, so the injector asks every `AuthMiddleware` itself.
//!
//! [`ToolInjectionMiddleware`]: crate::middleware::ToolInjectionMiddleware

use super::Access;
use crate::{Context, middleware, tools::Tool};

/// What the checks say about the caller of `ctx` using `tool`: hidden when
/// the tool's own checks deny it, refused with the error of the first
/// `AuthMiddleware` that denies it, and otherwise allowed.  Over stdio
/// every check passes.
pub(crate) fn injected_access(
    ctx: &Context,
    tool: &Tool,
    rules: &crate::visibility::Rules,
) -> middleware::Access {
    let access = Access::of(ctx);
    if !rules.allows(super::Component::Tool(tool.definition())) || !tool.visible_to(&access) {
        return middleware::Access::Hidden;
    }
    let layers = ctx.server().read().middleware.auth_layers();
    let mut refusals = layers
        .iter()
        .map(|auth| auth.authorize_tool(ctx, &access, tool));
    let refusal = refusals.find_map(Result::err);
    refusal.map_or(middleware::Access::Allowed, middleware::Access::Refused)
}

/// The injected tool that a `tools/call` of `name` reaches for the caller
/// of `ctx`: that of the first injector in the chain that serves `name` to
/// the caller.  None when the server's own tool answers.
pub(crate) fn reached_tool(ctx: &Context, name: &str) -> Option<Tool> {
    let injectors = ctx.server().read().middleware.injectors();
    injectors
        .iter()
        .find_map(|injector| injector.serving(ctx, name))
}

#[cfg(test)]
mod tests;
