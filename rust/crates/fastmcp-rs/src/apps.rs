//! MCP Apps: tools that hosts render with an HTML user interface.
//!
//! A tool links to its interface with [`Tool::ui`](crate::tools::Tool::ui)
//! or `#[tool(ui = "..")]`, naming a `ui://` resource that serves the HTML.
//! A server with either advertises the MCP Apps extension.

use serde_json::{Value, json};

use crate::protocol;

/// The MIME type of an MCP Apps HTML resource.  A `ui://` resource has it
/// unless the resource names another.
pub const UI_MIME_TYPE: &str = "text/html;profile=mcp-app";

/// The MCP Apps extension's identifier in `capabilities.extensions`.
pub const UI_EXTENSION_ID: &str = "io.modelcontextprotocol/ui";

/// Extension entries to merge into `capabilities.extensions`: the MCP Apps
/// entry when any tool links to an interface or any resource is a `ui://`
/// resource, and nothing otherwise.
pub(crate) fn extensions(
    tools: &[protocol::Tool],
    resources: &[protocol::Resource],
) -> Vec<(String, Value)> {
    let linked = tools
        .iter()
        .filter_map(|tool| tool.meta.as_ref())
        .any(|meta| meta.0.contains_key("ui"));
    let served = resources.iter().any(|resource| is_ui(&resource.uri));
    let entry = json!({ "mimeTypes": [UI_MIME_TYPE] });
    (linked || served)
        .then_some((UI_EXTENSION_ID.to_owned(), entry))
        .into_iter()
        .collect()
}

/// The `_meta` value a tool with `ui = uri` carries.
pub(crate) fn tool_meta(uri: &str) -> Value {
    json!({ "ui": { "resourceUri": uri } })
}

/// The MIME type a resource at `uri` has when it names none.
pub(crate) fn default_mime_type(uri: &str) -> Option<&'static str> {
    is_ui(uri).then_some(UI_MIME_TYPE)
}

fn is_ui(uri: &str) -> bool {
    uri.get(..5)
        .is_some_and(|scheme| scheme.eq_ignore_ascii_case("ui://"))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::default_mime_type;

    #[rstest]
    #[case::ui("ui://weather/dashboard", Some("text/html;profile=mcp-app"))]
    #[case::upper("UI://weather", Some("text/html;profile=mcp-app"))]
    #[case::other("config://app", None)]
    #[case::short("ui:", None)]
    fn ui_resources_default_to_the_app_mime_type(
        #[case] uri: &str,
        #[case] mime_type: Option<&str>,
    ) {
        assert_eq!(default_mime_type(uri), mime_type);
    }
}
