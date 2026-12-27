//! Content blocks a tool can return: text, images, audio, and files.

use base64::{Engine, engine::general_purpose::STANDARD};

use crate::protocol;

/// One content block of a tool result.
pub type Content = protocol::ContentBlock;

/// An image, sent base64-encoded.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Image {
    data: Vec<u8>,
    mime_type: String,
}

impl Image {
    /// An image from its bytes and MIME type, such as `image/png`.
    pub fn new(data: impl Into<Vec<u8>>, mime_type: impl Into<String>) -> Self {
        Self {
            data: data.into(),
            mime_type: mime_type.into(),
        }
    }
}

impl From<Image> for Content {
    fn from(image: Image) -> Self {
        Content::image(STANDARD.encode(image.data), image.mime_type)
    }
}

/// An audio clip, sent base64-encoded.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Audio {
    data: Vec<u8>,
    mime_type: String,
}

impl Audio {
    /// Audio from its bytes and MIME type, such as `audio/wav`.
    pub fn new(data: impl Into<Vec<u8>>, mime_type: impl Into<String>) -> Self {
        Self {
            data: data.into(),
            mime_type: mime_type.into(),
        }
    }
}

impl From<Audio> for Content {
    fn from(audio: Audio) -> Self {
        Content::audio(STANDARD.encode(audio.data), audio.mime_type)
    }
}

/// A file, sent as an embedded resource at `file:///<name>`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct File {
    name: String,
    data: Vec<u8>,
    mime_type: String,
}

impl File {
    /// A file from its name, bytes, and MIME type.
    pub fn new(
        name: impl Into<String>,
        data: impl Into<Vec<u8>>,
        mime_type: impl Into<String>,
    ) -> Self {
        Self {
            name: name.into(),
            data: data.into(),
            mime_type: mime_type.into(),
        }
    }
}

impl From<File> for Content {
    fn from(file: File) -> Self {
        let uri = format!("file:///{}", file.name);
        let contents = protocol::ResourceContents::blob(STANDARD.encode(file.data), uri);
        Content::resource(contents.with_mime_type(file.mime_type))
    }
}
