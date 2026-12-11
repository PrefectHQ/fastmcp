//! The result of a tool call, as the client sees it.

use serde::de::DeserializeOwned;
use serde_json::Value;

use crate::{client::ClientError, protocol};

/// A tool's successful result.
#[derive(Clone, Debug, PartialEq)]
pub struct ToolCallResult {
    result: protocol::CallToolResult,
}

impl ToolCallResult {
    pub(crate) fn new(result: protocol::CallToolResult) -> Self {
        Self { result }
    }

    /// The result's `structuredContent`, decoded as `T`.  Missing structured
    /// content decodes as JSON `null`, so `Option<T>` gives `None` and `()`
    /// succeeds.  A result whose `_meta.fastmcp.wrap_result` is `true`
    /// carries a value that is not an object, such as an integer, as
    /// `{"result": value}`; `data` decodes the `result` value.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Decode`] when the structured content does not
    /// decode as `T`, including when it is missing and `T` does not accept
    /// `null`.
    pub fn data<T: DeserializeOwned>(&self) -> Result<T, ClientError> {
        Ok(serde_json::from_value(self.structured())?)
    }

    /// The structured content that [`data`](Self::data) decodes, with a
    /// wrapped value taken out of `{"result": value}`.  It is not generic,
    /// so one function record covers every outcome in the coverage report.
    fn structured(&self) -> Value {
        let mut value = self.result.structured_content.clone().unwrap_or_default();
        let meta = self
            .result
            .meta
            .as_ref()
            .and_then(|meta| meta.get("fastmcp"));
        if meta.and_then(|fastmcp| fastmcp.get("wrap_result")) == Some(&Value::Bool(true)) {
            value = value.get_mut("result").map_or(Value::Null, Value::take);
        }
        value
    }

    /// The text of the result's first text block.
    pub fn text(&self) -> Option<&str> {
        self.result
            .content
            .iter()
            .find_map(|block| Some(block.as_text()?.text.as_str()))
    }

    /// The whole result as the protocol defines it.
    pub fn raw(&self) -> &protocol::CallToolResult {
        &self.result
    }
}

/// A tool call that returned a result with `isError: true`.
#[derive(Clone, Debug, PartialEq, thiserror::Error)]
#[error("{message}")]
pub struct ToolCallError {
    tool: String,
    message: String,
    result: Box<protocol::CallToolResult>,
}

impl ToolCallError {
    pub(crate) fn new(tool: &str, result: protocol::CallToolResult) -> Self {
        let text = result.content.iter().filter_map(|block| block.as_text());
        let message = text.map(|t| t.text.as_str()).collect::<Vec<_>>().join("\n");
        Self {
            tool: tool.to_owned(),
            message,
            result: Box::new(result),
        }
    }

    /// The name of the tool that failed.
    pub fn tool(&self) -> &str {
        &self.tool
    }

    /// The error's text: the result's text blocks, one per line.
    pub fn message(&self) -> &str {
        &self.message
    }

    /// The whole result as the protocol defines it.
    pub fn raw(&self) -> &protocol::CallToolResult {
        &self.result
    }
}

#[cfg(test)]
mod tests {
    use super::ToolCallError;
    use crate::{protocol::CallToolResult, tools::Content};

    fn failed() -> ToolCallError {
        let blocks = vec![Content::text("first"), Content::text("second")];
        ToolCallError::new("forecast", CallToolResult::error(blocks))
    }

    #[test]
    fn the_error_names_the_tool() {
        assert_eq!(failed().tool(), "forecast");
    }

    #[test]
    fn the_message_has_every_text_block_on_its_own_line() {
        assert_eq!(failed().message(), "first\nsecond");
    }
}
