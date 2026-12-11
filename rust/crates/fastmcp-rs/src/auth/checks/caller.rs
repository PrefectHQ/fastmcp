//! The caller of the request that the running task serves, for code that
//! has no [`Context`](crate::Context) to ask: rmcp's `Mcp-Param-*` header
//! check, and the [`ServerHandle`](crate::ServerHandle) lookups and
//! `call_tool` that a handler or a middleware makes.
//!
//! The dispatcher runs each request's middleware chain and handler in a
//! task-local scope that holds its caller, and the HTTP service runs
//! rmcp's handling of each request in one.  A task the handler spawns is
//! outside the scope, as is code that runs outside any request.

use std::future::Future;

use super::Access;
use crate::protocol;

/// What a request's scope holds.
#[derive(Clone)]
struct Scope {
    access: Access,
    /// The definition of the tool the request calls, when a provider
    /// serves it.  rmcp's header check reads it, since that check's lookup
    /// is synchronous and a provider's is not.
    provided: Option<protocol::Tool>,
}

tokio::task_local! {
    static CALLER: Scope;
}

/// Runs `serve` with `caller` as the caller that [`current_caller`]
/// returns while it runs.
pub(crate) async fn with_caller<F: Future>(caller: Access, serve: F) -> F::Output {
    with_caller_calling(caller, None, serve).await
}

/// [`with_caller`], with `provided`, the definition of the tool a provider
/// serves that the request calls, which [`provided_tool`] returns.
pub(crate) async fn with_caller_calling<F: Future>(
    caller: Access,
    provided: Option<protocol::Tool>,
    serve: F,
) -> F::Output {
    CALLER
        .scope(
            Scope {
                access: caller,
                provided,
            },
            serve,
        )
        .await
}

/// The caller of the request the running task serves, or `None` outside
/// any request.
pub(crate) fn current_caller() -> Option<Access> {
    CALLER.try_with(|scope| scope.access.clone()).ok()
}

/// The definition of the tool named `name` that a provider serves and the
/// request the running task serves calls.
pub(crate) fn provided_tool(name: &str) -> Option<protocol::Tool> {
    let provided = CALLER.try_with(|scope| scope.provided.clone()).ok();
    provided.flatten().filter(|tool| tool.name == name)
}

#[cfg(test)]
mod tests;
