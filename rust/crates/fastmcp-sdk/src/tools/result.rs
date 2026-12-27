//! What a tool returns: [`ToolResult`] and the [`IntoToolResult`]
//! conversions.

use schemars::JsonSchema;
use serde::Serialize;
use serde_json::Value;

use crate::{
    protocol::{self, JsonObject},
    tools::{Audio, Content, File, Image, ToolError, schema::output_schema},
};

/// A tool result with full control over its content, structured content,
/// and `_meta`.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct ToolResult {
    content: Vec<Content>,
    structured_content: Option<Value>,
    meta: Option<JsonObject>,
    // Only automatic conversions depend on the schema. A handler can
    // always supply its own structured content with `structured`.
    omit_structured_without_schema: bool,
}

impl ToolResult {
    /// A result with these content blocks.
    pub fn new(content: impl IntoIterator<Item = Content>) -> Self {
        Self {
            content: content.into_iter().collect(),
            ..Self::default()
        }
    }

    /// Sets `structuredContent`, which a client decodes as typed data.
    #[must_use]
    pub fn structured(mut self, value: Value) -> Self {
        self.structured_content = Some(value);
        self.omit_structured_without_schema = false;
        self
    }

    /// Sets the result's `_meta`.
    #[must_use]
    pub fn meta(mut self, meta: JsonObject) -> Self {
        self.meta = Some(meta);
        self
    }

    /// A result whose structured content is `value`, with the same value as
    /// a JSON text block for clients that read only text.
    fn json(value: Value) -> Self {
        Self::automatic(Content::text(value.to_string()), value)
    }

    fn string(value: String) -> Self {
        Self::automatic(Content::text(&value), Value::String(value))
    }

    fn automatic(text: Content, value: Value) -> Self {
        Self {
            omit_structured_without_schema: !value.is_object(),
            structured_content: Some(value),
            ..Self::new([text])
        }
    }

    pub(crate) fn without_output_schema(mut self) -> Self {
        if self.omit_structured_without_schema {
            self.structured_content = None;
        }
        self
    }

    /// The result with its structured content sent as `{"result": value}`
    /// and `_meta.fastmcp.wrap_result` set, which tells a client to unwrap
    /// it, as fastmcp for Python does.  A result that has no structured
    /// content, or that a server has already wrapped, is unchanged.
    pub(crate) fn wrapped(mut self) -> Self {
        let fastmcp = self.meta.as_ref().and_then(|meta| meta.get("fastmcp"));
        if fastmcp.and_then(|f| f.get("wrap_result")) == Some(&Value::Bool(true)) {
            return self;
        }
        let Some(value) = self.structured_content.take() else {
            return self;
        };
        let flag = serde_json::json!({ "fastmcp": { "wrap_result": true } });
        let flag = flag.as_object().cloned().unwrap_or_default();
        self.meta = Some(crate::tools::merge(self.meta.unwrap_or_default(), flag));
        self.structured(serde_json::json!({ "result": value }))
    }

    pub(crate) fn into_protocol(self) -> protocol::CallToolResult {
        let mut result = protocol::CallToolResult::success(self.content);
        result.structured_content = self.structured_content;
        result.meta = self.meta.map(protocol::MetaObject);
        result
    }
}

/// A tool result with an output schema generated from `T`. Without a
/// schema, only JSON objects produce `structuredContent`.
///
/// Return `Json(value)` for a struct; a bare struct is not a tool result.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Json<T>(pub T);

/// A type that a tool can return.
#[diagnostic::on_unimplemented(
    message = "`{Self}` cannot be returned from a tool",
    note = "wrap a serializable value, such as a struct or a Vec, in fastmcp::Json to return it as structured content: Json<Vec<T>>, not Vec<T>"
)]
pub trait IntoToolResult {
    /// The schema of the result's structured content, when it has one.
    fn output_schema() -> Option<JsonObject> {
        None
    }

    /// Converts the value into a tool result.
    ///
    /// # Errors
    ///
    /// Returns the tool error the value carries, or an unexpected error when
    /// it cannot be serialized.
    fn into_tool_result(self) -> Result<ToolResult, ToolError>;
}

impl IntoToolResult for ToolResult {
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(self)
    }
}

impl IntoToolResult for String {
    fn output_schema() -> Option<JsonObject> {
        output_schema::<String>()
    }

    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::string(self))
    }
}

impl IntoToolResult for &'static str {
    fn output_schema() -> Option<JsonObject> {
        output_schema::<String>()
    }

    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::string(self.to_owned()))
    }
}

impl IntoToolResult for () {
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::default())
    }
}

impl IntoToolResult for Content {
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::new([self]))
    }
}

impl IntoToolResult for Image {
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::new([self.into()]))
    }
}

impl IntoToolResult for Audio {
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::new([self.into()]))
    }
}

impl IntoToolResult for File {
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::new([self.into()]))
    }
}

impl<T: Serialize + JsonSchema> IntoToolResult for Json<T> {
    fn output_schema() -> Option<JsonObject> {
        output_schema::<T>()
    }

    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::json(serde_json::to_value(self.0)?))
    }
}

macro_rules! primitive_results {
    ($($t:ty),*) => {$(
        impl IntoToolResult for $t {
            fn output_schema() -> Option<JsonObject> { output_schema::<$t>() }
            fn into_tool_result(self) -> Result<ToolResult, ToolError> { Ok(ToolResult::json(self.into())) }
        }
    )*};
}

primitive_results!(
    i8, i16, i32, i64, isize, u8, u16, u32, u64, usize, f32, f64, bool
);

impl<T: IntoToolResult, E: Into<ToolError>> IntoToolResult for Result<T, E> {
    fn output_schema() -> Option<JsonObject> {
        T::output_schema()
    }

    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        self.map_err(Into::into)?.into_tool_result()
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::ToolResult;
    use crate::tools::Content;

    fn with_meta(meta: Value) -> ToolResult {
        ToolResult::new([Content::text("5")]).meta(serde_json::from_value(meta).unwrap_or_default())
    }

    #[rstest]
    #[case::a_value(
        with_meta(json!({ "fastmcp": { "tags": ["a"] } })).structured(json!(5)),
        with_meta(json!({ "fastmcp": { "tags": ["a"], "wrap_result": true } })).structured(json!({ "result": 5 }))
    )]
    #[case::already_wrapped(
        with_meta(json!({ "fastmcp": { "wrap_result": true } })).structured(json!({ "result": 5 })),
        with_meta(json!({ "fastmcp": { "wrap_result": true } })).structured(json!({ "result": 5 }))
    )]
    #[case::no_structured_content(
        ToolResult::new([Content::text("5")]),
        ToolResult::new([Content::text("5")])
    )]
    fn wrapping_sends_the_value_under_result(
        #[case] result: ToolResult,
        #[case] expected: ToolResult,
    ) {
        assert_eq!(result.wrapped(), expected);
    }
}
