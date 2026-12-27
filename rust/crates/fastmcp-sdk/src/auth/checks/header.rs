//! The tool lookup that rmcp's HTTP service makes to check a request's
//! `Mcp-Param-*` headers against its body, before any handler runs.
//!
//! rmcp makes it through `ServerHandler::get_tool`, which has no request,
//! so the HTTP service runs it in a scope that holds the caller, as
//! `caller` describes.  A tool the caller may not see answers as an unknown tool does,
//! so that a mismatched header cannot tell the caller the tool exists.  A
//! tool that a provider or a mounted server serves is looked up by the
//! HTTP service before rmcp runs, through the provider as a call looks it
//! up, and the scope holds its definition.

use super::caller::{current_caller, provided_tool};
use crate::{auth::Access, protocol, server::ServerHandle};

/// The definition of the tool named `name`, when the caller may run it.
/// Outside a caller's scope the caller is one with no token.
pub(crate) fn caller_tool(server: &ServerHandle, name: &str) -> Option<protocol::Tool> {
    // An injected or transformed definition can replace a local one.
    // Even an absent result is final when the HTTP lookup ran.
    if current_caller().is_some() {
        return provided_tool(name);
    }
    crate::tools::serve::runnable(server, &Access::new(None, false), name)
}

#[cfg(feature = "http-server")]
#[cfg(test)]
mod tests;
