//! The tool lookup that rmcp's HTTP service makes to check a request's
//! `Mcp-Param-*` headers against its body, before any handler runs.
//!
//! rmcp makes it through `ServerHandler::get_tool`, which has no request,
//! so the HTTP service runs it in a scope that holds the caller, as
//! `caller` describes.  A tool the caller may not see answers as an unknown tool does,
//! so that a mismatched header cannot tell the caller the tool exists.

use super::caller::current_caller;
use crate::{auth::Access, protocol, server::ServerHandle};

/// The definition of the tool named `name`, when the caller may run it.
/// Outside a caller's scope the caller is one with no token.
pub(crate) fn caller_tool(server: &ServerHandle, name: &str) -> Option<protocol::Tool> {
    let access = current_caller().unwrap_or_else(|| Access::new(None, false));
    crate::tools::serve::runnable(server, &access, name)
}

#[cfg(feature = "http-server")]
#[cfg(test)]
mod tests;
