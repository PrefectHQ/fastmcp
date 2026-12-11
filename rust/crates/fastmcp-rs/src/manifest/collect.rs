//! Listing a server's components for the manifest.
//!
//! The manifest lists what an anonymous client lists, so each list runs as
//! a request through the server's middleware, from a detached context that
//! has no access token and no HTTP headers.  That way middleware, mounted
//! servers, providers, skills, and auth checks shape the manifest as they
//! shape a client's lists, and nothing here knows about any of them.

use serde_json::json;
use tokio_util::sync::CancellationToken;

use super::{
    Environment, GENERATION, Manifest, ManifestError, ManifestListing, RMCP_VERSION, ServerInfo,
    components::{PromptInfo, ResourceInfo, TemplateInfo, ToolInfo},
};
use crate::{
    Context, RequestSnapshot, ServerHandle,
    middleware::{Hooked, run},
    prompts::serve::ListPrompts,
    protocol,
    resources::serve::{ListResourceTemplates, ListResources},
    tools::serve::ListTools,
};

/// What Python's inspect reports for every server's capabilities.
fn capabilities() -> serde_json::Value {
    json!({
        "tools": { "listChanged": true },
        "resources": { "subscribe": false, "listChanged": false },
        "prompts": { "listChanged": false },
        "logging": {},
    })
}

pub(super) async fn manifest(server: &ServerHandle) -> Result<Manifest, ManifestError> {
    let tools = list(server, "tools/list", "tools", ListTools(None)).await?;
    let prompts = list(server, "prompts/list", "prompts", ListPrompts(None)).await?;
    let resources = list(server, "resources/list", "resources", ListResources(None)).await?;
    let templates = list(
        server,
        "resources/templates/list",
        "resource templates",
        ListResourceTemplates(None),
    )
    .await?;
    let identity = server.info().server_info.clone();
    let (instructions, version) = {
        let components = server.read();
        (components.instructions.clone(), components.version.clone())
    };
    Ok(Manifest {
        server: ServerInfo {
            name: server.name(),
            instructions,
            version,
            website_url: identity.website_url,
            icons: identity.icons,
            generation: GENERATION,
            capabilities: capabilities(),
        },
        environment: Environment {
            fastmcp: crate::version().to_owned(),
            mcp: RMCP_VERSION.to_owned(),
        },
        tools: tools.tools.iter().map(ToolInfo::of).collect(),
        prompts: prompts.prompts.iter().map(PromptInfo::of).collect(),
        resources: resources.resources.iter().map(ResourceInfo::of).collect(),
        templates: (templates.resource_templates.iter())
            .map(TemplateInfo::of)
            .collect(),
    })
}

/// Runs `operation` through `server`'s middleware as an anonymous caller
/// and returns the whole list, before paging.
async fn list<O: Hooked>(
    server: &ServerHandle,
    method: &str,
    what: &'static str,
    operation: O,
) -> Result<O::Output, ManifestError> {
    let ctx = anonymous(server, method).map_err(|error| ManifestError::new(what, error))?;
    ctx.insert(ManifestListing);
    let outcome = run(server, operation, ctx).await;
    O::settle(outcome, false, what).map_err(|error| ManifestError::new(what, error))
}

/// The context of a request with no token, no headers, and no client.
fn anonymous(server: &ServerHandle, method: &str) -> Result<Context, crate::Error> {
    let mut meta = protocol::RequestMetaObject::new();
    meta.set_protocol_version(protocol::ProtocolVersion::V_2026_07_28);
    meta.set_client_capabilities(protocol::ClientCapabilities::default());
    let request = RequestSnapshot {
        request_id: protocol::RequestId::Number(0),
        method: method.to_owned(),
        meta,
        http_headers: None,
        access_token: None,
        transport: None,
    };
    Context::detached(server, request, (), CancellationToken::new())
}
