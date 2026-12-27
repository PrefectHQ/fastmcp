//! [`PromptsAsTools`]: `list_prompts` and `get_prompt` tools.

use serde::Deserialize;
use serde_json::{Value, json};

use super::{
    arguments, definition, failed,
    json::{Ordered, Style, write},
    nested, optional_object, passed_on, string_output, text_result,
};
use crate::{
    Context,
    middleware::RequestError,
    prompts::serve::GetPrompt,
    protocol::{
        CallToolRequestParams, ContentBlock, GetPromptRequestParams, GetPromptResponse,
        GetPromptResult, JsonObject, Prompt,
    },
    transforms::{Next, ServedTool, ToolKind, Transform},
};

const LIST: &str = "list_prompts";
const GET: &str = "get_prompt";

/// Adds two tools that serve the server's prompts, as Python `FastMCP`'s
/// `PromptsAsTools` does, for clients that call tools and nothing else:
///
/// - `list_prompts` answers with each prompt's name, description, and
///   arguments, as JSON text;
/// - `get_prompt` renders a prompt by name, with optional arguments, and
///   answers with its messages as JSON text.
///
/// Both run through the server's middleware, as a client's `prompts/list`
/// and `prompts/get` do, so a prompt hidden from the caller stays hidden,
/// and a prompt that asks the client for input asks through `get_prompt`.
///
/// ```
/// use fastmcp::{FastMCP, transforms::PromptsAsTools};
///
/// let server = FastMCP::new("prompts").add_transform(PromptsAsTools::new());
/// # drop(server);
/// ```
#[derive(Clone, Copy, Debug, Default)]
pub struct PromptsAsTools {
    _private: (),
}

impl PromptsAsTools {
    /// The transform.
    pub fn new() -> Self {
        Self::default()
    }

    /// The tool named `name`, when it is one of this transform's.
    fn tool(name: &str) -> Option<ServedTool> {
        match name {
            LIST => Some(list_tool()),
            GET => Some(get_tool()),
            _ => None,
        }
    }
}

impl Transform for PromptsAsTools {
    fn list_tools(
        &self,
        mut tools: Vec<ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        tools.extend([list_tool(), get_tool()]);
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

/// The `list_prompts` tool.
fn list_tool() -> ServedTool {
    let definition = definition(
        LIST,
        "List Prompts",
        "List all available prompts.\n\nReturns JSON with prompt metadata including name, description,\nand optional arguments.",
        json!({ "type": "object", "additionalProperties": false, "properties": {} }),
        Some(string_output()),
    );
    ServedTool::new(
        definition,
        |_: CallToolRequestParams, ctx: Context| async move {
            let prompts = ctx.list_prompts().await?.iter().map(prompt_entry).collect();
            Ok(text_result(write(
                &Ordered::Array(prompts),
                Style::Indented,
            )))
        },
    )
}

/// A prompt as `list_prompts` describes it.
fn prompt_entry(prompt: &Prompt) -> Ordered {
    let arguments = prompt.arguments.iter().flatten().map(|argument| {
        Ordered::object([
            ("name", json!(argument.name).into()),
            ("description", json!(argument.description).into()),
            ("required", json!(argument.required).into()),
        ])
    });
    Ordered::object([
        ("name", json!(prompt.name).into()),
        ("description", json!(prompt.description).into()),
        ("arguments", Ordered::Array(arguments.collect())),
    ])
}

/// The arguments of `get_prompt`.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct GetArguments {
    name: String,
    #[serde(default)]
    arguments: Option<JsonObject>,
}

/// The `get_prompt` tool.
fn get_tool() -> ServedTool {
    let definition = definition(
        GET,
        "Get Prompt",
        "Get a prompt by name with optional arguments.\n\nReturns the rendered prompt as JSON with a messages array.\nArguments should be provided as a dict mapping argument names\nto values.",
        json!({
            "type": "object",
            "additionalProperties": false,
            "properties": {
                "name": { "description": "The name of the prompt to get", "type": "string" },
                "arguments": optional_object("Optional arguments for the prompt"),
            },
            "required": ["name"],
        }),
        Some(string_output()),
    );
    ServedTool::new(
        definition,
        |params: CallToolRequestParams, ctx: Context| async move {
            let asked: GetArguments = arguments(&params)?;
            let mut request = GetPromptRequestParams::new(asked.name.clone());
            request.arguments = asked.arguments;
            request.input_responses = params.input_responses;
            request.request_state = params.request_state;
            let masked = || format!("Error rendering prompt {}", super::repr(&asked.name));
            let rendered = nested::call(&ctx, GetPrompt(request), masked).await;
            let unknown = crate::prompts::registry::unknown(&asked.name);
            let python = format!("Unknown prompt: {}", super::repr(&asked.name));
            match rendered.map_err(|error| failed(&ctx, error, &unknown, &python))? {
                GetPromptResponse::Complete(result) => Ok(text_result(messages(&result))),
                other => passed_on(other.into()),
            }
        },
    )
}

/// A rendered prompt as `get_prompt` answers with it: each message's role
/// and its text, or its content as JSON when it is not text.
fn messages(result: &GetPromptResult) -> String {
    let messages = result.messages.iter().map(|message| {
        let content = match &message.content {
            ContentBlock::Text(text) => json!(text.text),
            other => serde_json::to_value(other).unwrap_or(Value::Null),
        };
        Ordered::object([
            ("role", json!(message.role).into()),
            ("content", content.into()),
        ])
    });
    let result = Ordered::object([("messages", Ordered::Array(messages.collect()))]);
    write(&result, Style::Indented)
}
