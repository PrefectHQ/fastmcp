//! Answering `completion/complete`.

use crate::{
    Context, ProtocolError,
    context::Incoming,
    middleware::RequestError,
    protocol::{CompleteRequestParams, CompleteResult},
    server::dispatch::Operation,
};

/// A `completion/complete` request.
pub(crate) struct Complete(pub(crate) CompleteRequestParams);

impl Operation for Complete {
    type Output = CompleteResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("completion/complete")
    }

    /// The server offers no completions of its own, so, as rmcp's own
    /// handler does for a server without the `completions` capability, it
    /// answers that it does not know the method.  A middleware can answer
    /// the request in its `on_complete` hook.
    fn answer(
        self,
        _: Context,
    ) -> impl Future<Output = Result<CompleteResult, RequestError>> + Send {
        let error = ProtocolError::method_not_found("completion/complete");
        std::future::ready(Err(error.into()))
    }
}
