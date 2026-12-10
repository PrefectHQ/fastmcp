//! MCP Apps: tools that hosts render with an HTML user interface.

use serde_json::{Value, json};

use crate::protocol;

/// Extension entries to merge into `capabilities.extensions`.
pub(crate) fn extensions(
    tools: &[protocol::Tool],
    resources: &[protocol::Resource],
) -> Vec<(String, Value)> {
    let _ = (tools, resources);
    Vec::new()
}

/// The `_meta` value a tool with `ui = uri` carries.
pub(crate) fn tool_meta(uri: &str) -> Value {
    json!({ "ui": { "resourceUri": uri } })
}
