//! The `Mcp-Param-*` header check (SEP-2243) for the tool a call reaches.
//!
//! rmcp's HTTP transport checks a call's `Mcp-Param-*` headers against the
//! tool's `x-mcp-header` annotations before the server sees the request,
//! and answers a mismatch with HTTP 400.  It reads the tool's definition
//! through the synchronous `ServerHandler::get_tool`, which cannot ask a
//! provider or supply a request context to an injection guard. The HTTP
//! service resolves the call first and holds the definition in the
//! caller's scope while rmcp handles the request.

use serde_json::Value;
use tokio_util::sync::CancellationToken;

use super::dispatch;
use crate::{
    AccessToken, Context, RequestSnapshot, ServerHandle,
    auth::Access,
    context::Incoming,
    protocol::{ProtocolVersion, Tool},
};

/// Header validation cannot expose the schema of a tool the child's
/// middleware would refuse. A normal call still receives that refusal.
#[derive(Clone, Copy)]
pub(super) struct HeaderLookup;

/// The definition of the tool that `body` calls, for a call whose headers
/// rmcp checks. A visible injection takes precedence over a registration.
/// On a server with transforms, it is the definition of whatever tool the
/// called name reaches through them, the server's own included, so that
/// rmcp checks the headers against the tool as the client called it.
/// The lookup gets a context with the request's headers and access token,
/// as the call's own lookup does.
pub(crate) async fn called_tool(
    server: &ServerHandle,
    parts: &http::request::Parts,
    body: &[u8],
    access: &mut Access,
) -> Option<Tool> {
    let (id, name, meta) = called(parts, body)?;
    let token = parts.extensions.get::<AccessToken>().cloned();
    access.requested = crate::versions::VersionSpec::requested(&meta);
    let headers = parts.headers.iter().map(|(name, value)| {
        let value = String::from_utf8_lossy(value.as_bytes()).into_owned();
        (name.as_str().to_owned(), value)
    });
    let snapshot = RequestSnapshot {
        request_id: id,
        method: "tools/call".to_owned(),
        meta,
        http_headers: Some(headers.collect()),
        access_token: token,
        transport: Some(crate::context::TransportKind::StreamableHttp),
    };
    let ctx = Context::detached(server, snapshot, (), CancellationToken::new()).ok()?;
    ctx.insert(HeaderLookup);
    let ctx = ctx.for_call(Incoming::method("tools/call").on(&name, None));
    if let Some(injected) = server.injected_tool(&name, Some(&ctx)) {
        return injected.ok();
    }
    if crate::transforms::server::transformed(server) {
        // The transforms decide which tool the name reaches and how it
        // binds headers; one that fails leaves the call unchecked here and
        // refused when it runs.
        let found = crate::transforms::server::tool(server, &ctx, &name, Some(access), true, None);
        return found
            .await
            .ok()
            .flatten()
            .map(|tool| tool.definition().clone());
    }
    if let Some(own) = crate::tools::serve::runnable(server, access, &name) {
        return Some(own);
    }
    let provided = dispatch::found_tool(server, &name, &ctx).await;
    // A tool the server's `AuthMiddleware` hides gets no header check, so
    // that a mismatched header answers as it does for an absent tool.
    provided.filter(|tool| crate::tools::serve::layers_allow(server, access, tool))
}

/// The request id and tool name of `body`, when it is a `tools/call` made
/// with a protocol version whose headers rmcp checks.
pub(crate) fn called(
    parts: &http::request::Parts,
    body: &[u8],
) -> Option<(
    crate::protocol::RequestId,
    String,
    crate::protocol::RequestMetaObject,
)> {
    let version = parts.headers.get("mcp-protocol-version")?.to_str().ok()?;
    let message: Value = serde_json::from_slice(body).ok()?;
    let checked =
        version >= ProtocolVersion::STANDARD_HEADERS.as_str() && message["method"] == "tools/call";
    let id = serde_json::from_value(message["id"].clone()).ok()?;
    let name = message["params"]["name"].as_str()?;
    let meta = serde_json::from_value(message["params"]["_meta"].clone()).unwrap_or_default();
    checked.then(|| (id, name.to_owned(), meta))
}
