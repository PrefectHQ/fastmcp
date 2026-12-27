//! What a server tells clients about itself: its capabilities, name,
//! version, and instructions.

use rmcp::model::{
    ExtensionCapabilities, PromptsCapability, ProtocolVersion, ResourcesCapability,
    ServerCapabilities, ServerConfig, ToolsCapability,
};
use serde_json::{Value, from_value};

use super::handle::Components;
use crate::protocol::{self, JsonObject};

/// Logged when a resource is registered at a URI that a skill serves.
pub(crate) const SHADOWED_WARNING: &str = "a skill serves this resource's URI, so reads get the skill's file and the resource is never read";

/// Warns about each fixed resource whose URI a skill serves.  The Python
/// and Go ports warn here too, because there the later registration
/// replaces the earlier one.
pub(crate) fn warn_shadowed(components: &Components) {
    let resources = components.resources.list();
    let shadowed = resources
        .iter()
        .filter(|r| components.skills.serves(&r.uri));
    for resource in shadowed {
        tracing::warn!(uri = resource.uri, "{SHADOWED_WARNING}");
    }
}

/// The server's capabilities and identity, from its components as they
/// are now.
/// `extensions` is each extension's identifier and settings, which the
/// caller reads without holding the registry's lock.
pub(crate) fn server_config(
    components: &Components,
    extensions: Vec<(String, JsonObject)>,
) -> ServerConfig {
    let mut capabilities = ServerCapabilities::default();
    // Components can come and go while the server serves, and every list
    // change reaches a `subscriptions/listen` stream, so the three lists
    // are always advertised, with the notifications they can send.
    let mut tools = ToolsCapability::default();
    tools.list_changed = Some(true);
    capabilities.tools = Some(tools);
    let mut resources = ResourcesCapability::default();
    resources.list_changed = Some(true);
    resources.subscribe = Some(true);
    capabilities.resources = Some(resources);
    let mut prompts = PromptsCapability::default();
    prompts.list_changed = Some(true);
    capabilities.prompts = Some(prompts);
    // Any handler can send `notifications/message` through its `Context`,
    // and the spec requires a server that does to declare `logging`.
    capabilities.logging = Some(JsonObject::new());
    // Completion is declared while something can answer, as Python
    // registers its handler only once a completion handler exists.
    capabilities.completions = components.completes().then(JsonObject::new);
    // A template's URI stands in for the resources it serves, so that a
    // `ui://` template alone advertises the MCP Apps extension.  Every
    // caller gets the same capabilities, so a component with auth checks
    // does not count: a caller it is hidden from would learn it exists.
    let (mut resources, templates) = components.resources.list_unguarded();
    resources.extend(templates.into_iter().map(as_resource));
    let tools = components.tools.iter().filter(|tool| tool.auth.is_empty());
    let tools: Vec<_> = tools.map(|tool| tool.definition().clone()).collect();
    let apps: JsonObject = crate::apps::extensions(&tools, &resources)
        .into_iter()
        .collect();
    let mut all: ExtensionCapabilities = from_value(Value::Object(apps)).unwrap_or_default();
    all.extend(extensions);
    let extensions = all;
    capabilities.extensions = (!extensions.is_empty()).then_some(extensions);
    let version = components
        .version
        .clone()
        .unwrap_or_else(|| crate::version().to_owned());
    let mut config = ServerConfig::new(capabilities)
        .with_server_info(
            components
                .display
                .implementation(components.name.clone(), version),
        )
        .with_protocol_version(ProtocolVersion::V_2026_07_28);
    config.instructions.clone_from(&components.instructions);
    config
}

fn as_resource(template: protocol::ResourceTemplate) -> protocol::Resource {
    protocol::Resource::new(template.uri_template, template.name)
}
