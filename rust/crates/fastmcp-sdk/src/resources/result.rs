//! What a resource returns: [`ResourceResult`] and the
//! [`IntoResourceResult`] conversions.

use std::{path::PathBuf, time::Duration};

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
    /// The bytes of the file at the path, sent as text when the MIME type
    /// is a text type and as a blob otherwise.
    File(Vec<u8>, PathBuf),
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

    /// The contents of the file at `path`, whose MIME type decides whether
    /// they are sent as text.
    pub(crate) fn file(bytes: Vec<u8>, path: PathBuf) -> Self {
        Self::of(Body::File(bytes, path))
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

    fn into_protocol(
        self,
        uri: &str,
        mime_type: Option<&str>,
    ) -> Result<protocol::ResourceContents, ResourceError> {
        let mime_type = self.mime_type.as_deref().or(mime_type);
        let body = match self.body {
            Body::File(bytes, path) if mime_type.is_some_and(is_text) => {
                Body::Text(String::from_utf8(bytes).map_err(|_| not_text(&path))?)
            }
            Body::File(bytes, _) => Body::Blob(bytes),
            body => body,
        };
        let (contents, fallback) = match body {
            Body::Text(text) => (protocol::ResourceContents::text(text, uri), TEXT),
            Body::Blob(bytes) | Body::File(bytes, _) => (
                protocol::ResourceContents::blob(STANDARD.encode(bytes), uri),
                BINARY,
            ),
        };
        let contents = contents.with_mime_type(mime_type.unwrap_or(fallback));
        Ok(match self.meta {
            Some(meta) => contents.with_meta(protocol::MetaObject(meta)),
            None => contents,
        })
    }
}

/// Whether contents of this MIME type are sent as text: a `text/` type, or
/// JSON, XML, or JavaScript.  The Python library sends only `text/` types as
/// text; the Go port's rule is followed here, so that a JSON file reads as
/// JSON.
fn is_text(mime_type: &str) -> bool {
    let base = mime_type.split(';').next().unwrap_or_default();
    let base = base.trim().to_ascii_lowercase();
    base.starts_with("text/")
        || base.ends_with("json")
        || base.ends_with("xml")
        || base == "application/javascript"
}

/// The error for a file with a text MIME type that is not UTF-8.  The Python
/// library's read fails the same way, where encoding it as JSON would
/// replace the bytes without a word.
fn not_text(path: &std::path::Path) -> ResourceError {
    tracing::warn!(path = %path.display(), "a file resource with a text MIME type is not UTF-8");
    ResourceError::new(format!("Error reading file {}", path.display()))
}

/// A resource result with full control over its contents and `_meta`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ResourceResult {
    contents: Vec<ResourceContent>,
    meta: Option<JsonObject>,
    ttl: Option<Duration>,
    cache_scope: Option<protocol::CacheScope>,
}

impl ResourceResult {
    /// A result with these contents.
    pub fn new(contents: impl IntoIterator<Item = ResourceContent>) -> Self {
        Self {
            contents: contents.into_iter().collect(),
            meta: None,
            ttl: None,
            cache_scope: None,
        }
    }

    /// Sets the result's `_meta`.
    #[must_use]
    pub fn meta(mut self, meta: JsonObject) -> Self {
        self.meta = Some(meta);
        self
    }

    /// How long a client may keep this read, which replaces the TTL of
    /// [`Resource::cache`](crate::resources::Resource::cache) and
    /// [`FastMCP::cache`](crate::FastMCP::cache) for it.  A TTL of zero
    /// marks the read as stale at once.
    #[must_use]
    pub fn ttl(mut self, ttl: Duration) -> Self {
        self.ttl = Some(ttl);
        self
    }

    /// Who may keep this read, which replaces the scope of
    /// [`Resource::cache`](crate::resources::Resource::cache) and
    /// [`FastMCP::cache`](crate::FastMCP::cache) for it.
    #[must_use]
    pub fn cache_scope(mut self, scope: protocol::CacheScope) -> Self {
        self.cache_scope = Some(scope);
        self
    }

    /// The protocol result for a read of `uri`.  `mime_type` is the
    /// resource's, for contents that do not name their own.
    pub(crate) fn into_protocol(
        self,
        uri: &str,
        mime_type: Option<&str>,
    ) -> Result<protocol::ReadResourceResult, ResourceError> {
        let contents = self.contents.into_iter();
        let contents = contents.map(|c| c.into_protocol(uri, mime_type));
        let mut result = protocol::ReadResourceResult::new(contents.collect::<Result<_, _>>()?);
        result.meta = self.meta.map(protocol::MetaObject);
        result.ttl_ms = self.ttl.map(millis);
        result.cache_scope = self.cache_scope;
        Ok(result)
    }
}

/// `ttl` in whole milliseconds, as the protocol sends it.
pub(crate) fn millis(ttl: Duration) -> u64 {
    u64::try_from(ttl.as_millis()).unwrap_or(u64::MAX)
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
