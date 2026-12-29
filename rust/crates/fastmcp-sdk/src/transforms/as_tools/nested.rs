//! Requests these transforms' tools make of their own server, through its
//! middleware, answered as the client would be answered: an input request
//! comes back as it is, for the tool to pass on.
//!
//! `Context::get_prompt` and `Context::read_resource` refuse a component
//! that asks for input, because there is no client to ask; these tools
//! have one, the client that called them.

use crate::{
    Context,
    middleware::{Hooked, RequestError},
};

/// Runs `operation` through the server's middleware as a request nested in
/// the one `ctx` serves.  An unexpected error comes back as `context`'s
/// text, followed by the error's own unless the server masks error
/// details, as Python's in-process calls word it.
pub(in crate::transforms) async fn call<O: Hooked>(
    ctx: &Context,
    operation: O,
    context: impl FnOnce() -> String,
) -> Result<O::Output, RequestError> {
    match ctx.call(operation).await {
        Err(error) if error.cause().is_some() => {
            tracing::warn!(%error, "an in-process call failed with an unexpected error");
            if ctx.mask_error_details() {
                Err(RequestError::new(context()))
            } else {
                Err(RequestError::new(format!("{}: {error}", context())))
            }
        }
        outcome => outcome,
    }
}
