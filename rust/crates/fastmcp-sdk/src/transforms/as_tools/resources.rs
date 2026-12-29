//! [`ResourcesAsTools`]: `list_resources` and `read_resource` tools.

use serde::Deserialize;
use serde_json::{Value, json};

use super::{
    arguments, definition, failed,
    json::{Ordered, Style, write},
    nested, passed_on, string_output, text_result,
};
use crate::{
    Context,
    middleware::RequestError,
    protocol::{
        CallToolRequestParams, ReadResourceRequestParams, ReadResourceResponse, ReadResourceResult,
        ToolAnnotations,
    },
    resources::serve::ReadResource,
    transforms::{Next, ServedTool, ToolKind, Transform},
};

const LIST: &str = "list_resources";
const READ: &str = "read_resource";

/// Adds two tools that serve the server's resources, as Python
/// `FastMCP`'s `ResourcesAsTools` does, for clients that call tools and
/// nothing else:
///
/// - `list_resources` answers with each fixed resource's URI, name,
///   description and MIME type, then each template's URI template, name,
///   and description, as JSON text;
/// - `read_resource` reads a URI, a fixed resource's or one a template
///   matches, and answers with its text, or its bytes in base64.  A read
///   with several contents answers with them as a JSON list.
///
/// Both run through the server's middleware, as a client's
/// `resources/list` and `resources/read` do, so a resource hidden from the
/// caller stays hidden, and a resource that asks the client for input asks
/// through `read_resource`.  Both are marked read-only.
///
/// ```
/// use fastmcp::{FastMCP, transforms::ResourcesAsTools};
///
/// let server = FastMCP::new("docs").add_transform(ResourcesAsTools::new());
/// # drop(server);
/// ```
#[derive(Clone, Copy, Debug, Default)]
pub struct ResourcesAsTools {
    _private: (),
}

impl ResourcesAsTools {
    /// The transform.
    pub fn new() -> Self {
        Self::default()
    }

    /// The tool named `name`, when it is one of this transform's.
    fn tool(name: &str) -> Option<ServedTool> {
        match name {
            LIST => Some(list_tool()),
            READ => Some(read_tool()),
            _ => None,
        }
    }
}

impl Transform for ResourcesAsTools {
    fn list_tools(
        &self,
        mut tools: Vec<ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        tools.extend([list_tool(), read_tool()]);
        std::future::ready(Ok(tools))
    }

    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> Result<Option<ServedTool>, RequestError> {
        match Self::tool(name) {
            Some(tool) => Ok(Some(tool)),
            None => next.get(name, ctx).await,
        }
    }
}

/// `tool` marked read-only, as Python marks both tools.
fn read_only(mut tool: crate::protocol::Tool) -> crate::protocol::Tool {
    tool.annotations = Some(ToolAnnotations::new().read_only(true));
    tool
}

/// The `list_resources` tool.
fn list_tool() -> ServedTool {
    let definition = read_only(definition(
        LIST,
        "List Resources",
        "List all available resources and resource templates.\n\nReturns JSON with resource metadata. Static resources have a\n'uri' field, while templates have a 'uri_template' field with\nplaceholders like {name}.",
        json!({ "type": "object", "additionalProperties": false, "properties": {} }),
        Some(string_output()),
    ));
    ServedTool::new(
        definition,
        |_: CallToolRequestParams, ctx: Context| async move {
            let resources = ctx.list_resources().await?;
            let templates = ctx.list_resource_templates().await?;
            let fixed = resources.iter().map(|resource| {
                Ordered::object([
                    ("uri", json!(resource.uri).into()),
                    ("name", json!(resource.name).into()),
                    ("description", json!(resource.description).into()),
                    ("mime_type", json!(resource.mime_type).into()),
                ])
            });
            let variable = templates.iter().map(|template| {
                Ordered::object([
                    ("uri_template", json!(template.uri_template).into()),
                    ("name", json!(template.name).into()),
                    ("description", json!(template.description).into()),
                ])
            });
            let listed = Ordered::Array(fixed.chain(variable).collect());
            Ok(text_result(write(&listed, Style::Indented)))
        },
    )
}

/// The arguments of `read_resource`.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ReadArguments {
    uri: String,
}

/// The `read_resource` tool.
fn read_tool() -> ServedTool {
    let definition = read_only(definition(
        READ,
        "Read Resource",
        "Read a resource by its URI.\n\nFor static resources, provide the exact URI. For variable\nresources, provide the URI with template parameters filled in.\n\nReturns the resource content as a string. Binary content is\nbase64-encoded.",
        json!({
            "type": "object",
            "additionalProperties": false,
            "properties": {
                "uri": { "description": "The URI of the resource to read", "type": "string" },
            },
            "required": ["uri"],
        }),
        Some(string_output()),
    ));
    ServedTool::new(
        definition,
        |params: CallToolRequestParams, ctx: Context| async move {
            let asked: ReadArguments = arguments(&params)?;
            let mut request = ReadResourceRequestParams::new(asked.uri.clone());
            request.input_responses = params.input_responses;
            request.request_state = params.request_state;
            let masked = || format!("Error reading resource {}", super::repr(&asked.uri));
            let read = nested::call(&ctx, ReadResource(request), masked).await;
            let unknown = crate::resources::registry::unknown(&asked.uri);
            let python = format!("Unknown resource: {}", super::repr(&asked.uri));
            match read.map_err(|error| failed(&ctx, error, &unknown, &python))? {
                ReadResourceResponse::Complete(result) => Ok(text_result(contents(&result))),
                other => passed_on(other.into()),
            }
        },
    )
}

/// A read as `read_resource` answers with it: one content's text or
/// base64 bytes as it is, and several contents as a JSON list of each one's
/// content and MIME type.
fn contents(result: &ReadResourceResult) -> String {
    // Each kind of contents carries its content and MIME type under the
    // same keys on the wire, whatever kinds the protocol adds.
    let parts: Vec<_> = result
        .contents
        .iter()
        .map(|contents| serde_json::to_value(contents).unwrap_or_default())
        .map(|value| {
            let content = value.get("text").or_else(|| value.get("blob"));
            let content = content
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned();
            (
                content,
                value.get("mimeType").cloned().unwrap_or(Value::Null),
            )
        })
        .collect();
    if let [(content, _)] = parts.as_slice() {
        return content.clone();
    }
    let listed = parts.into_iter().map(|(content, mime_type)| {
        Ordered::object([
            ("content", json!(content).into()),
            ("mime_type", mime_type.into()),
        ])
    });
    write(&Ordered::Array(listed.collect()), Style::Dumps)
}
