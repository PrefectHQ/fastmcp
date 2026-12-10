//! What a resource returns: [`ResourceResult`] and the
//! [`IntoResourceResult`] conversions.

use base64::{Engine, engine::general_purpose::STANDARD};
use serde::Serialize;

use crate::{
    Json,
    protocol::{self, JsonObject},
    resources::ResourceError,
};

/// The MIME type of text contents when neither the contents nor the
/// resource names one.
const TEXT: &str = "text/plain";
/// The MIME type of binary contents when neither the contents nor the
/// resource names one.
const BINARY: &str = "application/octet-stream";

#[derive(Clone, Debug, PartialEq, Eq)]
enum Body {
    Text(String),
    Blob(Vec<u8>),
}

/// One item of a resource's contents: text or bytes, with an optional MIME
/// type and `_meta`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ResourceContent {
    body: Body,
    mime_type: Option<String>,
    meta: Option<JsonObject>,
}

impl ResourceContent {
    /// Text contents.
    pub fn text(text: impl Into<String>) -> Self {
        Self::of(Body::Text(text.into()))
    }

    /// Binary contents, sent base64-encoded.
    pub fn blob(bytes: impl Into<Vec<u8>>) -> Self {
        Self::of(Body::Blob(bytes.into()))
    }

    fn of(body: Body) -> Self {
        Self {
            body,
            mime_type: None,
            meta: None,
        }
    }

    /// The MIME type of these contents.  Without one they take the
    /// resource's MIME type.
    #[must_use]
    pub fn mime_type(mut self, mime_type: impl Into<String>) -> Self {
        self.mime_type = Some(mime_type.into());
        self
    }

    /// Sets the contents' `_meta`.
    #[must_use]
    pub fn meta(mut self, meta: JsonObject) -> Self {
        self.meta = Some(meta);
        self
    }

    fn into_protocol(self, uri: &str, mime_type: Option<&str>) -> protocol::ResourceContents {
        let (contents, fallback) = match self.body {
            Body::Text(text) => (protocol::ResourceContents::text(text, uri), TEXT),
            Body::Blob(bytes) => (
                protocol::ResourceContents::blob(STANDARD.encode(bytes), uri),
                BINARY,
            ),
        };
        let mime_type = self.mime_type.as_deref().or(mime_type).unwrap_or(fallback);
        let contents = contents.with_mime_type(mime_type);
        match self.meta {
            Some(meta) => contents.with_meta(protocol::MetaObject(meta)),
            None => contents,
        }
    }
}

/// A resource result with full control over its contents and `_meta`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ResourceResult {
    contents: Vec<ResourceContent>,
    meta: Option<JsonObject>,
}

impl ResourceResult {
    /// A result with these contents.
    pub fn new(contents: impl IntoIterator<Item = ResourceContent>) -> Self {
        Self {
            contents: contents.into_iter().collect(),
            meta: None,
        }
    }

    /// Sets the result's `_meta`.
    #[must_use]
    pub fn meta(mut self, meta: JsonObject) -> Self {
        self.meta = Some(meta);
        self
    }

    /// The protocol result for a read of `uri`.  `mime_type` is the
    /// resource's, for contents that do not name their own.
    pub(crate) fn into_protocol(
        self,
        uri: &str,
        mime_type: Option<&str>,
    ) -> protocol::ReadResourceResult {
        let contents = self.contents.into_iter();
        let contents = contents.map(|c| c.into_protocol(uri, mime_type)).collect();
        let mut result = protocol::ReadResourceResult::new(contents);
        result.meta = self.meta.map(protocol::MetaObject);
        result
    }
}

/// A type that a resource can return.
#[diagnostic::on_unimplemented(
    message = "`{Self}` cannot be returned from a resource",
    note = "return a String, Vec<u8>, fastmcp::Json, or ResourceResult"
)]
pub trait IntoResourceResult {
    /// The MIME type that resources returning this type list, unless the
    /// resource names its own.
    fn mime_type() -> Option<&'static str> {
        None
    }

    /// Converts the value into a resource result.
    ///
    /// # Errors
    ///
    /// Returns the resource error the value carries, or an unexpected error
    /// when it cannot be serialized.
    fn into_resource_result(self) -> Result<ResourceResult, ResourceError>;
}

impl IntoResourceResult for ResourceResult {
    fn into_resource_result(self) -> Result<ResourceResult, ResourceError> {
        Ok(self)
    }
}

impl IntoResourceResult for String {
    fn mime_type() -> Option<&'static str> {
        Some(TEXT)
    }

    fn into_resource_result(self) -> Result<ResourceResult, ResourceError> {
        Ok(ResourceResult::new([ResourceContent::text(self)]))
    }
}

impl IntoResourceResult for &'static str {
    fn mime_type() -> Option<&'static str> {
        Some(TEXT)
    }

    fn into_resource_result(self) -> Result<ResourceResult, ResourceError> {
        Ok(ResourceResult::new([ResourceContent::text(self)]))
    }
}

impl IntoResourceResult for Vec<u8> {
    fn mime_type() -> Option<&'static str> {
        Some(BINARY)
    }

    fn into_resource_result(self) -> Result<ResourceResult, ResourceError> {
        Ok(ResourceResult::new([ResourceContent::blob(self)]))
    }
}

impl<T: Serialize> IntoResourceResult for Json<T> {
    fn mime_type() -> Option<&'static str> {
        Some("application/json")
    }

    fn into_resource_result(self) -> Result<ResourceResult, ResourceError> {
        let text = serde_json::to_string(&self.0)?;
        Ok(ResourceResult::new([ResourceContent::text(text)]))
    }
}

impl<T: IntoResourceResult, E: Into<ResourceError>> IntoResourceResult for Result<T, E> {
    fn mime_type() -> Option<&'static str> {
        T::mime_type()
    }

    fn into_resource_result(self) -> Result<ResourceResult, ResourceError> {
        self.map_err(Into::into)?.into_resource_result()
    }
}
