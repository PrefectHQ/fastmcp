//! [`Forward`], and the handler of a changed tool.

use std::{fmt, sync::Arc};

use futures::future::BoxFuture;
use serde_json::Value;

use super::shape::Shape;
use crate::{
    Context,
    middleware::{ErrorKind, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse, JsonObject},
    transforms::ServedTool,
};

/// A function that answers calls in place of a changed tool.
pub(super) type ToolFn = Arc<
    dyn Fn(
            Context,
            JsonObject,
            Forward,
        ) -> BoxFuture<'static, Result<CallToolResponse, RequestError>>
        + Send
        + Sync,
>;

/// Calls the tool a [`ToolTransformConfig`](super::ToolTransformConfig)
/// changes, from the config's [`function`](super::ToolTransformConfig::function).
/// It is Python `FastMCP`'s `forward` and `forward_raw`.  The call keeps
/// the client's request, with its input answers and state, so a tool that
/// asks for input asks through the changed tool.
#[derive(Clone)]
pub struct Forward {
    shape: Arc<Shape>,
    parent: ServedTool,
    params: CallToolRequestParams,
    ctx: Context,
}

impl fmt::Debug for Forward {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Forward")
            .field("tool", &self.parent.definition().name)
            .finish_non_exhaustive()
    }
}

impl Forward {
    /// Calls the tool with `arguments` by their new names: refuses an
    /// argument the changed tool does not have and a missing required one,
    /// maps each name back to the tool's, and adds the values of hidden
    /// arguments.  An invalid-arguments error from the tool names the
    /// arguments by their new names.
    ///
    /// # Errors
    ///
    /// Returns the refusal, or what the tool returns.
    pub async fn call(&self, arguments: JsonObject) -> Result<CallToolResponse, RequestError> {
        let shape = &self.shape;
        checked(shape, &arguments)?;
        let mut mapped: JsonObject = arguments
            .into_iter()
            .map(|(name, value)| (shape.to_parent[&name].clone(), value))
            .collect();
        for (name, arg) in &shape.hidden {
            if let Some(value) = arg.hidden_value() {
                mapped.insert(name.clone(), value);
            }
        }
        let called = self.call_raw(mapped).await;
        called.map_err(|error| renamed(error, shape))
    }

    /// Calls the tool with `arguments` by the tool's own names, unchecked
    /// and unchanged.
    ///
    /// # Errors
    ///
    /// Returns what the tool returns.
    pub async fn call_raw(&self, arguments: JsonObject) -> Result<CallToolResponse, RequestError> {
        let mut params = self.params.clone();
        params.arguments = Some(arguments);
        self.parent.call(params, self.ctx.clone()).await
    }
}

/// An error for arguments the changed tool does not have, or for a
/// missing required one, in Python's words.
fn checked(shape: &Shape, arguments: &JsonObject) -> Result<(), RequestError> {
    let unknown: Vec<&str> = (arguments.keys())
        .filter(|name| !shape.to_parent.contains_key(*name))
        .map(String::as_str)
        .collect();
    if !unknown.is_empty() {
        return Err(RequestError::new(format!(
            "Got unexpected keyword argument(s): {}",
            unknown.join(", ")
        )));
    }
    let missing: Vec<&str> = (shape.required.iter())
        .filter(|name| !arguments.contains_key(*name))
        .map(String::as_str)
        .collect();
    if !missing.is_empty() {
        return Err(RequestError::new(format!(
            "Missing required argument(s): {}",
            missing.join(", ")
        )));
    }
    Ok(())
}

/// `error` with each renamed argument the tool's message quotes named as
/// the client gives it.
fn renamed(error: RequestError, shape: &Shape) -> RequestError {
    match error.into_kind() {
        ErrorKind::Message(mut message) => {
            for (new, old) in shape.to_parent.iter().filter(|(new, old)| new != old) {
                for end in ['"', '.', '['] {
                    message = message.replace(&format!("\"{old}{end}"), &format!("\"{new}{end}"));
                }
            }
            RequestError::new(message)
        }
        ErrorKind::Protocol(error) => RequestError::protocol(error),
        ErrorKind::Unexpected(error) => RequestError::unexpected(error),
    }
}

/// Answers a call of the changed tool: checks the client's arguments
/// against the changed schema and fills in their defaults, then runs
/// `function`, or forwards them when there is none.
pub(super) async fn run(
    shape: Arc<Shape>,
    function: Option<ToolFn>,
    parent: ServedTool,
    params: CallToolRequestParams,
    ctx: Context,
) -> Result<CallToolResponse, RequestError> {
    let mut arguments = params.arguments.clone().unwrap_or_default();
    let schema = &shape.definition.input_schema;
    let properties = schema.get("properties").and_then(Value::as_object);
    for (name, property) in properties.into_iter().flatten() {
        if let Some(default) = property
            .get("default")
            .filter(|_| !arguments.contains_key(name))
        {
            arguments.insert(name.clone(), default.clone());
        }
    }
    checked(&shape, &arguments)?;
    if let Some(reason) = crate::tools::args::mismatch(&Value::Object(arguments.clone()), schema) {
        return Err(RequestError::new(format!("invalid arguments: {reason}")));
    }
    let suppress_structured = shape.suppress_structured;
    let forward = Forward {
        shape,
        parent,
        params,
        ctx: ctx.clone(),
    };
    let mut response = match function {
        Some(function) => function(ctx, arguments, forward).await,
        None => forward.call(arguments).await,
    }?;
    if suppress_structured && let CallToolResponse::Complete(result) = &mut response {
        result.structured_content = None;
    }
    Ok(response)
}

#[cfg(test)]
mod tests {
    use super::{Shape, renamed};
    use crate::{middleware::RequestError, protocol, transforms::ToolTransformConfig};

    #[test]
    fn errors_quote_the_argument_name_the_client_used() {
        let mut tool = protocol::Tool::new_with_raw("read", None, protocol::JsonObject::new());
        let schema = serde_json::json!({"properties":{"path":{"type":"string"}}});
        tool.input_schema = std::sync::Arc::new(serde_json::from_value(schema).unwrap());
        let config = ToolTransformConfig::new()
            .argument("path", crate::transforms::ArgTransform::new().name("file"));
        let shape = Shape::new(&config, &tool).unwrap();
        let error = RequestError::new("invalid argument \"path\"");

        assert_eq!(
            renamed(error, &shape).to_string(),
            "invalid argument \"file\""
        );
    }

    #[test]
    fn renaming_arguments_keeps_unexpected_errors_private() {
        let tool = protocol::Tool::new_with_raw("read", None, protocol::JsonObject::new());
        let shape = Shape::new(&ToolTransformConfig::new(), &tool).unwrap();
        let error = RequestError::unexpected("private".into());
        assert!(renamed(error, &shape).cause().is_some());
    }

    #[test]
    fn renaming_arguments_preserves_a_protocol_error() {
        let tool = protocol::Tool::new_with_raw("read", None, protocol::JsonObject::new());
        let shape = Shape::new(&ToolTransformConfig::new(), &tool).unwrap();
        let error = crate::ProtocolError::invalid_params("missing");
        let result = renamed(RequestError::protocol(error.clone()), &shape);
        assert_eq!(result.as_protocol().unwrap().message(), error.message());
    }
}
