//! What a tool returns: [`ToolResult`] and the [`IntoToolResult`]
//! conversions.

use schemars::JsonSchema;
use serde::Serialize;
use serde_json::Value;

use crate::{
    protocol::{self, JsonObject},
    tools::{Audio, Content, File, Image, ToolError, schema::schema_for},
};

/// A tool result with full control over its content, structured content,
/// and `_meta`.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct ToolResult {
    content: Vec<Content>,
    structured_content: Option<Value>,
    meta: Option<JsonObject>,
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
        Self::new([Content::text(value.to_string())]).structured(value)
    }

    pub(crate) fn into_protocol(self) -> protocol::CallToolResult {
        let mut result = protocol::CallToolResult::success(self.content);
        result.structured_content = self.structured_content;
        result.meta = self.meta.map(protocol::MetaObject);
        result
    }
}

/// A value that serializes to JSON: as a tool result it is sent as
/// `structuredContent`, with an output schema generated from `T`.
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
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::new([Content::text(self)]))
    }
}

impl IntoToolResult for &'static str {
    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::new([Content::text(self)]))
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
        Some(schema_for::<T>())
    }

    fn into_tool_result(self) -> Result<ToolResult, ToolError> {
        Ok(ToolResult::json(serde_json::to_value(self.0)?))
    }
}

macro_rules! primitive_results {
    ($($t:ty),*) => {$(
        impl IntoToolResult for $t {
            fn output_schema() -> Option<JsonObject> { Some(schema_for::<$t>()) }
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
