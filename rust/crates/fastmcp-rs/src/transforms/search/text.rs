//! The text a search reads of each tool, and the result it answers with.

use serde_json::{Value, json};

use crate::{
    protocol::{self, CallToolResponse, CallToolResult, ContentBlock},
    transforms::as_tools::json::{Ordered, Style, write},
};

/// The text a search looks in: the tool's name, its description, and each
/// argument's name and description, joined by spaces, as Python joins
/// them.
pub(super) fn searchable(tool: &protocol::Tool) -> String {
    let mut parts = vec![tool.name.to_string()];
    parts.extend(
        tool.description
            .iter()
            .filter(|d| !d.is_empty())
            .map(ToString::to_string),
    );
    let properties = tool
        .input_schema
        .get("properties")
        .and_then(Value::as_object);
    for (name, property) in properties.into_iter().flatten() {
        parts.push(name.clone());
        let description = property.get("description").and_then(Value::as_str);
        parts.extend(description.filter(|d| !d.is_empty()).map(str::to_owned));
    }
    parts.join(" ")
}

/// The fields of a tool in the order Python lists them; any other field
/// follows them.
const FIELDS: [&str; 9] = [
    "name",
    "title",
    "description",
    "inputSchema",
    "execution",
    "outputSchema",
    "icons",
    "annotations",
    "_meta",
];

/// A tool as Python writes it in a search's result.
fn ordered(tool: &protocol::Tool) -> Ordered {
    let fields = serde_json::to_value(tool)
        .unwrap_or_default()
        .as_object()
        .cloned()
        .unwrap_or_default();
    let mut fields: Vec<_> = fields.into_iter().collect();
    fields.sort_by_key(|(key, _)| {
        FIELDS
            .iter()
            .position(|field| *field == key)
            .unwrap_or(FIELDS.len())
    });
    Ordered::Object(
        fields
            .into_iter()
            .map(|(key, value)| (key, value.into()))
            .collect(),
    )
}

/// The result of a search that found `tools`: the tools as JSON text and
/// as the structured result, as Python answers.  A search that found
/// nothing answers with no content and an empty result.
pub(super) fn found(tools: &[protocol::Tool]) -> CallToolResponse {
    let listed: Vec<Value> = tools
        .iter()
        .map(|tool| serde_json::to_value(tool).unwrap_or_default())
        .collect();
    let content = match tools {
        [] => Vec::new(),
        tools => {
            let tools = Ordered::Array(tools.iter().map(ordered).collect());
            vec![ContentBlock::text(write(&tools, Style::Pydantic))]
        }
    };
    let mut result = CallToolResult::success(content);
    result.structured_content = Some(json!({ "result": listed }));
    result.meta = serde_json::from_value(json!({ "fastmcp": { "wrap_result": true } })).ok();
    CallToolResponse::Complete(result)
}

/// The output schema of a search tool, as Python lists it.
pub(super) fn output_schema() -> Value {
    json!({
        "properties": {
            "result": {
                "anyOf": [
                    { "type": "string" },
                    { "items": { "additionalProperties": true, "type": "object" }, "type": "array" },
                ],
            },
        },
        "required": ["result"],
        "type": "object",
        "x-fastmcp-wrap-result": true,
    })
}
