//! The `Mcp-Param-*` header check (SEP-2243) for tools that providers
//! serve.
//!
//! rmcp's HTTP transport checks a call's `Mcp-Param-*` headers against the
//! tool's `x-mcp-header` annotations before the server sees the request,
//! and answers a mismatch with HTTP 400.  It reads the tool's definition
//! through the synchronous `ServerHandler::get_tool`, which cannot ask a
//! provider, whose lookup is asynchronous.  So the HTTP service looks up a
//! provider's tool first, and the caller's scope holds its definition
//! while rmcp handles the request (see `auth::checks::caller`).  A
//! provider's tool is then checked by rmcp's own rules and answered as rmcp
//! answers the server's own tools.

use serde_json::Value;
use tokio_util::sync::CancellationToken;

use super::dispatch;
use crate::{
    AccessToken, Context, RequestSnapshot, ServerHandle,
    auth::Access,
    context::Incoming,
    protocol::{ProtocolVersion, Tool},
};

/// The definition of the provider's tool that `body` calls, for a call
/// whose headers rmcp checks and that the server's own tools do not serve.
/// The lookup gets a context with the request's headers and access token,
/// as the call's own lookup does.
pub(crate) async fn called_tool(
    server: &ServerHandle,
    parts: &http::request::Parts,
    body: &[u8],
) -> Option<Tool> {
    let (id, name) = called(parts, body)?;
    let token = parts.extensions.get::<AccessToken>().cloned();
    let access = Access::new(token.clone(), false);
    let own = crate::tools::serve::runnable(server, &access, &name);
    let headers = parts.headers.iter().map(|(name, value)| {
        let value = String::from_utf8_lossy(value.as_bytes()).into_owned();
        (name.as_str().to_owned(), value)
    });
    let snapshot = RequestSnapshot {
        request_id: id,
        method: "tools/call".to_owned(),
        meta: crate::protocol::RequestMetaObject::default(),
        http_headers: Some(headers.collect()),
        access_token: token,
        transport: Some(crate::context::TransportKind::StreamableHttp),
    };
    let ctx = Context::detached(server, snapshot, (), CancellationToken::new()).ok()?;
    let ctx = ctx.for_call(Incoming::method("tools/call").on(&name, None));
    let provided = own
        .is_none()
        .then(|| dispatch::found_tool(server, &name, &ctx));
    let provided = futures::future::OptionFuture::from(provided)
        .await
        .flatten();
    // A tool the server's `AuthMiddleware` hides gets no header check, so
    // that a mismatched header answers as it does for an absent tool.
    provided.filter(|tool| crate::tools::serve::layers_allow(server, &access, tool))
}

/// The request id and tool name of `body`, when it is a `tools/call` made
/// with a protocol version whose headers rmcp checks.
fn called(
    parts: &http::request::Parts,
    body: &[u8],
) -> Option<(crate::protocol::RequestId, String)> {
    let version = parts.headers.get("mcp-protocol-version")?.to_str().ok()?;
    let message: Value = serde_json::from_slice(body).ok()?;
    let checked =
        version >= ProtocolVersion::STANDARD_HEADERS.as_str() && message["method"] == "tools/call";
    let id = serde_json::from_value(message["id"].clone()).ok()?;
    let name = message["params"]["name"].as_str()?;
    checked.then(|| (id, name.to_owned()))
}
