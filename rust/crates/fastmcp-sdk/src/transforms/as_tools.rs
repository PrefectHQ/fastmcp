//! [`PromptsAsTools`] and [`ResourcesAsTools`]: tools that list and read a
//! server's prompts and resources, for clients that call tools and nothing
//! else.

pub(super) mod json;
pub(super) mod nested;
mod prompts;
mod resources;

use std::sync::Arc;

use serde::de::DeserializeOwned;
use serde_json::{Value, json};

pub use self::{prompts::PromptsAsTools, resources::ResourcesAsTools};
use crate::{
    Context, ProtocolError,
    middleware::RequestError,
    protocol::{self, CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock},
};

/// The definition of a tool a transform serves of its own.
pub(in crate::transforms) fn definition(
    name: &str,
    title: &str,
    description: &str,
    input_schema: Value,
    output_schema: Option<Value>,
) -> protocol::Tool {
    let object =
        |schema: Value| serde_json::from_value::<protocol::JsonObject>(schema).unwrap_or_default();
    let mut tool = protocol::Tool::new_with_raw(
        name.to_owned(),
        Some(description.to_owned().into()),
        Arc::new(object(input_schema)),
    );
    tool.title = Some(title.to_owned());
    tool.output_schema = output_schema.map(|schema| Arc::new(object(schema)));
    tool
}

/// The output schema of a tool that answers with a string, as Python lists
/// it for a function that returns `str`.
pub(in crate::transforms) fn string_output() -> Value {
    json!({
        "properties": { "result": { "type": "string" } },
        "required": ["result"],
        "type": "object",
        "x-fastmcp-wrap-result": true,
    })
}

/// The schema of an optional object argument, as Python lists
/// `dict[str, Any] | None = None`: a client may send `null`.
pub(in crate::transforms) fn optional_object(description: &str) -> Value {
    json!({
        "anyOf": [{ "additionalProperties": true, "type": "object" }, { "type": "null" }],
        "default": null,
        "description": description,
    })
}

/// The result of a tool that answers with `text`, as Python sends a `str`:
/// a text block, and the same text wrapped as structured content.
pub(in crate::transforms) fn text_result(text: String) -> CallToolResponse {
    let wrapped = json!({ "result": text });
    let mut result = CallToolResult::success(vec![ContentBlock::text(text)]);
    result.structured_content = Some(wrapped);
    let meta = json!({ "fastmcp": { "wrap_result": true } });
    result.meta = serde_json::from_value(meta).ok();
    CallToolResponse::Complete(result)
}

/// `response`, an input request from a prompt or a resource, as the
/// response of a tool call, which carries the same input request.  The
/// protocol uses the same input request for all three operations.
pub(in crate::transforms) fn passed_on(
    response: protocol::ServerResult,
) -> Result<CallToolResponse, RequestError> {
    match response {
        protocol::ServerResult::InputRequiredResult(input) => {
            Ok(CallToolResponse::InputRequired(input))
        }
        _ => Err(RequestError::new("expected an input request")),
    }
}

/// The call's arguments as `A`, where a missing `arguments` is an empty
/// object.
pub(in crate::transforms) fn arguments<A: DeserializeOwned>(
    params: &CallToolRequestParams,
) -> Result<A, RequestError> {
    let arguments = Value::Object(params.arguments.clone().unwrap_or_default());
    serde_json::from_value(arguments)
        .map_err(|error| RequestError::new(format!("invalid arguments: {error}")))
}

/// `text` as Python's `repr` writes a string: in single quotes, or in
/// double quotes when it holds a single quote and no double quote.
pub(in crate::transforms) fn repr(text: &str) -> String {
    let quote = if text.contains('\'') && !text.contains('"') {
        '"'
    } else {
        '\''
    };
    let mut out = String::from(quote);
    for c in text.chars() {
        match c {
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if c == quote => {
                out.push('\\');
                out.push(c);
            }
            c => out.push(c),
        }
    }
    out.push(quote);
    out
}

/// The error a tool named `tool` answers with when its request of the
/// server failed with `error`.  A component the server does not serve to
/// the caller, which `unknown` recognizes, gets Python's text, `python`,
/// after the tool's name, or the tool's name alone when the server masks
/// error details, as Python masks it.  Another protocol error answers with
/// its message, which a tool call shows as a tool error.
pub(in crate::transforms) fn failed(
    ctx: &Context,
    error: RequestError,
    unknown: &ProtocolError,
    python: &str,
) -> RequestError {
    let Some(protocol) = error.as_protocol() else {
        return error;
    };
    if protocol.code() == unknown.code() && protocol.message() == unknown.message() {
        return refused(ctx, python);
    }
    RequestError::new(protocol.message().to_owned())
}

/// Errors name the tool as the client called it, including any namespace.
pub(in crate::transforms) fn refused(ctx: &Context, detail: &str) -> RequestError {
    let tool = repr(ctx.component());
    if ctx.mask_error_details() {
        RequestError::new(format!("Error calling tool {tool}"))
    } else {
        RequestError::new(format!("Error calling tool {tool}: {detail}"))
    }
}

#[cfg(test)]
mod tests {
    use super::{passed_on, repr};
    use crate::protocol::GetPromptResult;

    #[test]
    fn an_input_request_keeps_its_request_state() {
        let input = crate::protocol::InputRequiredResult::new(None, Some("state".to_owned()));
        let result = passed_on(crate::protocol::ServerResult::InputRequiredResult(input)).unwrap();
        assert!(
            matches!(result, crate::protocol::CallToolResponse::InputRequired(input) if input.request_state.as_deref() == Some("state"))
        );
    }

    #[test]
    fn only_input_requests_can_be_passed_on() {
        let result = passed_on(crate::protocol::ServerResult::GetPromptResult(
            GetPromptResult::new(Vec::new()),
        ));

        assert_eq!(result.unwrap_err().to_string(), "expected an input request");
    }

    #[test]
    fn unknown_names_are_quoted_as_python_quotes_them() {
        assert_eq!(repr("it's"), "\"it's\"");
        assert_eq!(repr("'\"\\\n\r\t"), "'\\'\"\\\\\\n\\r\\t'");
    }
}
