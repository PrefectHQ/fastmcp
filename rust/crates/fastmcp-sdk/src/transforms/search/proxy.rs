//! The call tool: calls a tool a search found, by name.

use std::sync::Arc;

use serde::Deserialize;
use serde_json::json;

use super::{SearchOptions, catalog::Catalog};
use crate::{
    Context,
    protocol::{CallToolRequestParams, JsonObject},
    tools::serve::CallTool,
    transforms::{
        ServedTool,
        as_tools::{arguments, definition, nested, optional_object, refused, repr},
    },
};

/// The arguments of the call tool.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct CallArguments {
    name: String,
    #[serde(default)]
    arguments: Option<JsonObject>,
}

/// The call tool of a search transform with `options`, which calls the
/// tools `catalog` holds.
///
/// It reaches only the tools a search could find: the name comes from the
/// model, so a tool the caller may not see answers as an unknown one.  The
/// call runs through the server's middleware, as a client's `tools/call`
/// does, and a tool that asks the client for input asks through it.
pub(super) fn tool(options: Arc<SearchOptions>, catalog: Catalog) -> ServedTool {
    let name = options.call_tool_name.clone();
    let definition = definition(
        &name,
        "Call Tool",
        "Call a tool by name with the given arguments.\n\nUse this to execute tools discovered via search_tools.",
        json!({
            "type": "object",
            "additionalProperties": false,
            "properties": {
                "name": { "description": "The name of the tool to call", "type": "string" },
                "arguments": optional_object("Arguments to pass to the tool"),
            },
            "required": ["name"],
        }),
        None,
    );
    ServedTool::new(
        definition,
        move |params: CallToolRequestParams, ctx: Context| {
            let (options, catalog) = (Arc::clone(&options), catalog.clone());
            async move {
                let asked: CallArguments = arguments(&params)?;
                if asked.name == options.search_tool_name || asked.name == options.call_tool_name {
                    let detail = format!(
                        "{} is a synthetic search tool and cannot be called via the call_tool proxy",
                        repr(&asked.name)
                    );
                    return Err(refused(&ctx, &detail));
                }
                if !catalog.contains(&ctx, &asked.name).await? {
                    let detail = format!("Unknown tool: {}", repr(&asked.name));
                    return Err(refused(&ctx, &detail));
                }
                let mut call = CallToolRequestParams::new(asked.name.clone());
                call.arguments = asked.arguments;
                call.input_responses = params.input_responses;
                call.request_state = params.request_state;
                let context = || format!("Error calling tool {}", repr(&asked.name));
                nested::call(&ctx, CallTool(call), context).await
            }
        },
    )
}
