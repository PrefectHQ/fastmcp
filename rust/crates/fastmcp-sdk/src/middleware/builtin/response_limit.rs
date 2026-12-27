//! [`ResponseLimitingMiddleware`].

use std::{collections::HashSet, sync::Arc};

use tracing::Level;

use super::emit;
use crate::{
    Context,
    middleware::{Middleware, Next, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, Tool},
};

const DEFAULT_MAX_SIZE: usize = 1_000_000;
const DEFAULT_SUFFIX: &str = "\n\n[Response truncated due to size limit]";

/// Cuts a tool result that is too large down to a single text block that
/// fits.  It joins the result's text blocks (or uses the result's JSON when
/// it has none), keeps the longest prefix that leaves the whole result,
/// encoded as JSON, within `max_size` bytes with the suffix added, and keeps
/// the result's `_meta` and `isError`.  Structured content and other blocks
/// are dropped.  It is Python `FastMCP`'s `ResponseLimitingMiddleware`.
///
/// Truncated text cannot match a tool's output schema, so the middleware
/// also hides the output schema of the tools it limits from `tools/list`,
/// as Python does.  A response that is not a plain tool result, such as one
/// that asks the client for input or starts a background task, is left
/// alone.
#[derive(Clone, Debug)]
pub struct ResponseLimitingMiddleware {
    max_size: usize,
    suffix: Arc<str>,
    tools: Option<HashSet<String>>,
}

impl Default for ResponseLimitingMiddleware {
    fn default() -> Self {
        Self::new()
    }
}

impl ResponseLimitingMiddleware {
    /// A limit of 1,000,000 bytes on every tool.
    pub fn new() -> Self {
        Self {
            max_size: DEFAULT_MAX_SIZE,
            suffix: DEFAULT_SUFFIX.into(),
            tools: None,
        }
    }

    /// The largest result, as encoded JSON in bytes, that is sent whole.
    ///
    /// # Panics
    ///
    /// Panics when `max_size` is zero.
    #[must_use]
    pub fn max_size(mut self, max_size: usize) -> Self {
        assert!(max_size > 0, "max_size must be positive");
        self.max_size = max_size;
        self
    }

    /// The text that ends a truncated result.  The default is
    /// `"\n\n[Response truncated due to size limit]"`.
    #[must_use]
    pub fn truncation_suffix(mut self, suffix: impl Into<String>) -> Self {
        self.suffix = suffix.into().into();
        self
    }

    /// Limits only the tools named, where by default every tool is limited.
    #[must_use]
    pub fn tools<S: Into<String>>(mut self, tools: impl IntoIterator<Item = S>) -> Self {
        self.tools = Some(tools.into_iter().map(Into::into).collect());
        self
    }

    fn limits(&self, tool: &str) -> bool {
        self.tools.as_ref().is_none_or(|tools| tools.contains(tool))
    }

    /// A result of the longest prefix of `text` that, with the suffix, fits
    /// `max_size`.  When even the suffix does not fit, the result is the
    /// suffix, because `max_size` is too small to hold any content.
    fn truncate(&self, text: &str, original: &CallToolResult) -> CallToolResult {
        let build = |prefix: &str| {
            let mut result = CallToolResult::success(vec![ContentBlock::text(format!(
                "{prefix}{}",
                self.suffix
            ))]);
            result.meta.clone_from(&original.meta);
            result.is_error = original.is_error;
            result
        };
        // The encoded result is longer than its text, so no prefix longer
        // than `max_size` bytes fits.  Dropping the rest first bounds the
        // index below by `max_size`, whatever the size of the text.
        let text = &text[..text.floor_char_boundary(self.max_size)];
        // Cut at character boundaries so a multi-byte character stays whole.
        let boundaries: Vec<usize> = text
            .char_indices()
            .map(|(index, _)| index)
            .chain([text.len()])
            .collect();
        let (mut low, mut high) = (0, boundaries.len() - 1);
        while low < high {
            let mid = (low + high).div_ceil(2);
            if encoded_size(&build(&text[..boundaries[mid]])) <= self.max_size {
                low = mid;
            } else {
                high = mid - 1;
            }
        }
        build(&text[..boundaries[low]])
    }
}

/// The length of the result's JSON.  A result always encodes: it holds
/// strings, numbers, and JSON values.
fn encoded_size(result: &CallToolResult) -> usize {
    serde_json::to_vec(result).map_or(usize::MAX, |bytes| bytes.len())
}

impl Middleware for ResponseLimitingMiddleware {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        for tool in &mut tools {
            if self.limits(&tool.name) {
                tool.output_schema = None;
            }
        }
        Ok(tools)
    }

    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let name = params.name.to_string();
        let result = match next.run(params, ctx).await? {
            CallToolResponse::Complete(result) => result,
            other => return Ok(other),
        };
        if !self.limits(&name) {
            return Ok(result.into());
        }
        let size = encoded_size(&result);
        if size <= self.max_size {
            return Ok(result.into());
        }
        emit(
            Level::WARN,
            &format!(
                "Tool '{name}' response exceeds size limit: {size} bytes > {} bytes, truncating",
                self.max_size
            ),
        );
        let texts: Vec<&str> = result
            .content
            .iter()
            .filter_map(|block| block.as_text().map(|text| text.text.as_str()))
            .collect();
        let text = if texts.is_empty() {
            serde_json::to_string(&result).unwrap_or_default()
        } else {
            texts.join("\n\n")
        };
        Ok(self.truncate(&text, &result).into())
    }
}
