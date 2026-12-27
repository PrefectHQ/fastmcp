//! Completion: suggestions for a prompt's argument or a resource
//! template's variable, which a client asks for with `completion/complete`
//! while a user types.
//!
//! A prompt completes an argument with
//! [`Prompt::complete`](crate::prompts::Prompt::complete), and a resource
//! template completes a variable with
//! [`Resource::complete`](crate::resources::Resource::complete).  A server
//! that answers for many components in one place sets a handler with
//! [`FastMCP::completion`](crate::FastMCP::completion), as Python `FastMCP`'s
//! `@mcp.completion` does.  The server declares the `completions`
//! capability only while some component or handler can answer.
//!
//! A completer is called with the request's [`Context`](crate::Context) and a
//! [`CompletionRequest`], and returns anything that is an
//! [`IntoCompletion`]: a list of strings, or a [`Completion`] that also
//! carries the total and whether more values exist.

mod completer;
mod request;
pub(crate) mod serve;
#[cfg(test)]
mod tests;

pub(crate) use self::completer::{Completer, Completers, Fallback, completer};
pub use self::request::{Completion, CompletionRequest, IntoCompletion};
