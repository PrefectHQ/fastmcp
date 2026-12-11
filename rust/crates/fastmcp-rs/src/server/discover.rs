//! Answering `server/discover`.

use rmcp::model::{DiscoverResult, ServerConfig};

use super::{dispatch::Operation, handler::SUPPORTED_VERSIONS};
use crate::{Context, context::Incoming, middleware::RequestError};

/// A `server/discover` request.
pub(crate) struct Discover;

impl Operation for Discover {
    type Output = DiscoverResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("server/discover")
    }

    /// What rmcp's own `discover` answers: the server's capabilities,
    /// instructions, and identity, and the versions it speaks.
    fn answer(
        self,
        ctx: Context,
    ) -> impl Future<Output = Result<DiscoverResult, RequestError>> + Send {
        let config = ServerConfig::clone(&ctx.server().info());
        let result = DiscoverResult::from_server_info(SUPPORTED_VERSIONS.to_vec(), config);
        std::future::ready(Ok(result))
    }
}
