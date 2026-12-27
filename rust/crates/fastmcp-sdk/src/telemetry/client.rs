//! A client's spans: one of kind `client` for each list, call, read, and
//! get, named as the server names its span.

use tracing::field::Empty;

use super::{Failure, Hooks, TOOL_ERROR};
use crate::{
    client::ClientError,
    protocol::{CallToolResult, JsonObject},
};

/// The span of one request a client sends, and the hooks that see it.
pub(crate) struct ClientSpan<'a> {
    span: tracing::Span,
    hooks: &'a Hooks,
}

/// Opens the span of a request with `method` for the tool, prompt, or
/// resource `key`, which is empty for a list.
pub(crate) fn client_span<'a>(hooks: &'a Hooks, method: &str, key: &str) -> ClientSpan<'a> {
    let named = matches!(method, "tools/call" | "prompts/get");
    let name = if named {
        format!("{method} {key}")
    } else {
        method.to_owned()
    };
    let span = span(&name, method, key);
    match method {
        "tools/call" => {
            span.record("gen_ai.tool.name", key);
            span.record("gen_ai.operation.name", "execute_tool");
        }
        "prompts/get" => {
            span.record("gen_ai.prompt.name", key);
        }
        "resources/read" | "skills/get" => {
            span.record("mcp.resource.uri", key);
        }
        _ => {}
    }
    ClientSpan { span, hooks }
}

fn span(name: &str, method: &str, key: &str) -> tracing::Span {
    tracing::info_span!(target: super::TARGET, "request", otel.name = name, otel.kind = "client", otel.status_code = Empty, otel.status_description = Empty, mcp.method.name = method, fastmcp.component.key = key, mcp.resource.uri = Empty, gen_ai.tool.name = Empty, gen_ai.operation.name = Empty, gen_ai.prompt.name = Empty, error.type = Empty, rpc.response.status_code = Empty)
}

impl ClientSpan<'_> {
    pub(crate) fn span(&self) -> tracing::Span {
        self.span.clone()
    }

    /// Lets each hook add the span's trace context to the `_meta` of a
    /// request with `method`.
    pub(crate) fn inject(&self, method: &str, meta: &mut JsonObject) {
        for hook in self.hooks.iter() {
            hook.inject(&self.span, method, meta);
        }
    }

    /// Records how the request ended, and returns its outcome.
    pub(crate) fn finish<T>(&self, outcome: Result<T, ClientError>) -> Result<T, ClientError> {
        if let Err(error) = &outcome {
            self.failed(error);
        }
        outcome
    }

    /// Records a request that failed with `error`: a JSON-RPC error by its
    /// code and the server's message, and any other error by its kind.
    fn failed(&self, error: &ClientError) {
        let failure = match error {
            ClientError::Protocol(error) => Failure::protocol(error),
            other => Failure::new(variant(other), other.to_string()),
        };
        failure.record(&self.span, self.hooks);
    }

    /// Records a tool's result, which fails the span when it has
    /// `isError: true`, with the text of its first content block.  The
    /// call itself succeeded, so no hook hears of it and the span gets no
    /// `exception` event, as in Python `FastMCP`.
    pub(crate) fn tool_result(&self, result: &CallToolResult) {
        if result.is_error != Some(true) {
            return;
        }
        let text = result.content.first().and_then(|block| block.as_text());
        let text = text.map_or("", |text| text.text.as_str());
        Failure::new(TOOL_ERROR, text).record_fields(&self.span);
    }
}

/// The name of `error`'s variant, such as `Timeout`, which is its
/// `error.type`, as Python records the class name of an exception.
fn variant(error: &ClientError) -> String {
    let debug = format!("{error:?}");
    let end = debug.find(['(', ' ', '{']).unwrap_or(debug.len());
    format!("ClientError::{}", &debug[..end])
}
