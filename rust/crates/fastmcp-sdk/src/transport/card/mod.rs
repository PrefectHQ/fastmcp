//! Server Cards: the JSON document that describes a remote server before a
//! client connects (SEP-2127).
//!
//! A card carries a server's identity, its HTTP endpoints, and the protocol
//! versions it speaks, and nothing about its tools, resources, or prompts.
//! [`FastMCP::server_card`](crate::FastMCP::server_card) publishes one at
//! `<endpoint>/server-card`.  The types here are fastmcp-sdk's own, in the
//! shape of the extension's `schema.ts`, and `ServerCard::validate` checks
//! the constraints of its `schema.json`.

mod config;
mod serve;
mod validate;

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

pub use config::ServerCardConfig;
pub(super) use serve::{CardService, card_path};
pub use validate::ServerCardError;

/// The JSON Schema URI that every card names in its `$schema`.
pub const SCHEMA_URL: &str =
    "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json";

/// The media type of a card.
pub const MEDIA_TYPE: &str = "application/mcp-server-card+json";

/// A static document that describes one remote MCP server.
///
/// The fields are the extension's, serialized under their JSON names:
/// `websiteUrl` and `_meta` are the camel-cased and underscored forms of
/// [`website_url`](Self::website_url) and [`meta`](Self::meta), and
/// `$schema` is [`schema`](Self::schema).  Absent optional fields are left
/// out of the JSON.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
#[non_exhaustive]
pub struct ServerCard {
    /// The schema this card conforms to, always [`SCHEMA_URL`].
    #[serde(rename = "$schema")]
    pub schema: String,
    /// The server's name in reverse-DNS form, such as `com.example/weather`.
    pub name: String,
    /// The server's version, the same one `server/discover` reports.
    pub version: String,
    /// What the server does, at most 100 characters.
    pub description: String,
    /// A name for display, at most 100 characters.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    /// The server's home page or documentation.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub website_url: Option<String>,
    /// Where the server's source code is.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub repository: Option<Repository>,
    /// Icons a client can show.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub icons: Option<Vec<Icon>>,
    /// The HTTP endpoints that serve the server.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remotes: Option<Vec<Remote>>,
    /// Vendor-specific data under reverse-DNS keys.
    #[serde(default, rename = "_meta", skip_serializing_if = "Option::is_none")]
    pub meta: Option<Map<String, Value>>,
}

/// The source repository of a server.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Repository {
    /// The repository's URL.
    pub url: String,
    /// The hosting service, such as `github`.
    pub source: String,
    /// The path to the server inside a monorepo.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub subfolder: Option<String>,
    /// The hosting service's identifier for the repository.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
}

/// An icon a client can show for the server.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Icon {
    /// An `http`, `https`, or `data:` URI.
    pub src: String,
    /// The media type, when the URI does not give it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mime_type: Option<String>,
    /// The sizes the icon suits, as `48x48` or `any`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sizes: Option<Vec<String>>,
    /// The theme the icon is drawn for.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub theme: Option<IconTheme>,
}

/// The background an icon is drawn for.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum IconTheme {
    /// For a light background.
    Light,
    /// For a dark background.
    Dark,
}

/// The transport of a [`Remote`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum RemoteType {
    /// Streamable HTTP, which fastmcp-sdk serves.
    StreamableHttp,
    /// The legacy HTTP+SSE transport.
    Sse,
}

/// One HTTP endpoint that serves the server.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
#[non_exhaustive]
pub struct Remote {
    /// The transport.
    #[serde(rename = "type")]
    pub kind: RemoteType,
    /// The endpoint's URL, or a template with `{variable}` placeholders.
    pub url: String,
    /// Headers the endpoint requires or accepts.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub headers: Option<Vec<KeyValueInput>>,
    /// The variables that the URL's placeholders name.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub variables: Option<BTreeMap<String, Input>>,
    /// The protocol versions the endpoint speaks, the same ones
    /// `server/discover` reports as `supportedVersions`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supported_protocol_versions: Option<Vec<String>>,
    /// Information that an extension defines for this endpoint, by
    /// extension identifier.  An entry does not say the server supports the
    /// extension.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub extensions_info: Option<BTreeMap<String, Map<String, Value>>>,
}

/// A value that a client supplies or that the card presets.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Input {
    /// What the value is for.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub description: Option<String>,
    /// Whether the connection needs it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub is_required: Option<bool>,
    /// Whether it is a secret.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub is_secret: Option<bool>,
    /// How to read it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub format: Option<InputFormat>,
    /// The value to use when the user gives none.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub default: Option<String>,
    /// An example of the expected form.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub placeholder: Option<String>,
    /// A fixed value the user cannot change.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<String>,
    /// The values the user may pick from.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub choices: Option<Vec<String>>,
}

/// How a client reads an [`Input`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum InputFormat {
    /// Text.
    String,
    /// A decimal number.
    Number,
    /// `true` or `false`.
    Boolean,
    /// A path on the user's file system.
    Filepath,
}

/// A named [`Input`], used for an HTTP header.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct KeyValueInput {
    /// The header's name.
    pub name: String,
    /// The input's own fields.
    #[serde(flatten)]
    pub input: Input,
    /// The variables that `{placeholders}` in the value name.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub variables: Option<BTreeMap<String, Input>>,
}

#[cfg(test)]
mod tests;
