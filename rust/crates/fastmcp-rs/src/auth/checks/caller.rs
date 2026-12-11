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

tokio::task_local! {
    static CALLER: Access;
}

/// Runs `serve` with `caller` as the caller that [`current_caller`]
/// returns while it runs.
pub(crate) async fn with_caller<F: Future>(caller: Access, serve: F) -> F::Output {
    CALLER.scope(caller, serve).await
}

/// The caller of the request the running task serves, or `None` outside
/// any request.
pub(crate) fn current_caller() -> Option<Access> {
    CALLER.try_with(Access::clone).ok()
}

#[cfg(test)]
mod tests;
