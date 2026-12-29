//! A description of a server as JSON, in the shape of the output of Python
//! `FastMCP`'s `fastmcp inspect --format fastmcp`.
//!
//! [`FastMCP::manifest`] lists the server's components the way a client
//! with no token sees them, and [`Manifest`] holds the result.  Use it to
//! review what a server offers, to compare one release with another, or to
//! compare a server with its Python twin.

mod collect;
mod components;
mod meta;

#[cfg(test)]
mod tests;

use serde::{Deserialize, Serialize};
use serde_json::Value;

pub use self::{
    components::{
        PromptArgumentInfo, PromptInfo, ResourceAnnotationsInfo, ResourceInfo, TemplateInfo,
        ToolAnnotationsInfo, ToolInfo,
    },
    meta::{ManifestListing, mark_mounted},
};
use crate::{FastMCP, protocol};

/// The version of rmcp that this crate is built against, which the
/// manifest reports as the protocol library, as Python's reports `mcp`.
/// A test compares it with the version in `Cargo.lock`.
const RMCP_VERSION: &str = "3.13.0";

/// The server generation that Python reports for a `FastMCP` 2.x and later
/// server.
const GENERATION: u8 = 2;

/// Why a manifest could not be made.
#[derive(Debug, thiserror::Error)]
#[error("manifest: listing {what}: {message}")]
pub struct ManifestError {
    what: &'static str,
    message: String,
}

impl ManifestError {
    pub(crate) fn new(what: &'static str, message: impl std::fmt::Display) -> Self {
        Self {
            what,
            message: message.to_string(),
        }
    }
}

/// A description of a server and every component it lists: the content of
/// `fastmcp inspect --format fastmcp`.
///
/// Every field is named as Python's output names it, so
/// [`to_json`](Self::to_json) is the JSON that Python prints, and a
/// manifest that Python printed reads back with [`serde_json`].
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct Manifest {
    /// The server's identity.
    pub server: ServerInfo,
    /// The versions that made this manifest.
    pub environment: Environment,
    /// The tools, in the order the server lists them.
    pub tools: Vec<ToolInfo>,
    /// The prompts.
    pub prompts: Vec<PromptInfo>,
    /// The resources, with the files of every skill.
    pub resources: Vec<ResourceInfo>,
    /// The resource templates.
    pub templates: Vec<TemplateInfo>,
}

/// The identity part of a [`Manifest`].
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct ServerInfo {
    /// The server's name.
    pub name: String,
    /// The text that tells a client how to use the server.
    pub instructions: Option<String>,
    /// The version set with [`FastMCP::version`], or `None` when the server
    /// has none of its own.
    pub version: Option<String>,
    /// The server's website.
    pub website_url: Option<String>,
    /// The server's icons.
    pub icons: Option<Vec<protocol::Icon>>,
    /// Python's server generation, which is 2 for every `FastMCP` server.
    pub generation: u8,
    /// The capabilities that Python reports for every server, not the ones
    /// this server advertises.
    pub capabilities: Value,
}

/// The versions that made a [`Manifest`].
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[non_exhaustive]
pub struct Environment {
    /// The version of fastmcp-sdk.
    pub fastmcp: String,
    /// The version of rmcp, the protocol library.
    pub mcp: String,
}

impl Manifest {
    /// The manifest as a JSON value.
    ///
    /// # Errors
    ///
    /// Never fails for a manifest that [`FastMCP::manifest`] made; the
    /// error is the one `serde_json` declares.
    pub fn to_value(&self) -> Result<Value, serde_json::Error> {
        serde_json::to_value(self)
    }

    /// The manifest as JSON text indented with two spaces, as Python
    /// prints it.
    ///
    /// # Errors
    ///
    /// Never fails for a manifest that [`FastMCP::manifest`] made; the
    /// error is the one `serde_json` declares.
    pub fn to_json(&self) -> Result<String, serde_json::Error> {
        serde_json::to_string_pretty(self)
    }
}

impl FastMCP {
    /// Describes this server as Python's `fastmcp inspect --format fastmcp`
    /// does: its identity, the versions that made the manifest, and every
    /// tool, prompt, resource, and resource template with its tags, icons,
    /// annotations, and `_meta`.
    ///
    /// The components are listed as a caller with no token sees them,
    /// through the server's middleware, so middleware can add components
    /// or remove them, and a component that an auth check refuses to an
    /// anonymous caller is left out.  Skills appear as the resources that
    /// serve them.  The listing does not start the server's lifespan and
    /// does not count as serving, so a server can be described before it
    /// is complete.  A component that a provider can list only once the
    /// lifespan started is missing.
    ///
    /// The manifest differs from Python's in these ways:
    ///
    /// - `environment.fastmcp` is this crate's version and
    ///   `environment.mcp` is rmcp's.
    /// - A resource template's `parameters` schema has one required string
    ///   property for each variable in its URI, because the template does
    ///   not keep a schema for them.
    /// - A component's tags are in the order they were given, where
    ///   Python's come from a set, in no fixed order.
    /// - `server.capabilities` is the value Python reports for every
    ///   server, not what this server advertises.
    ///
    /// # Errors
    ///
    /// Returns a [`ManifestError`] when a middleware or provider fails a
    /// list request.
    pub async fn manifest(&self) -> Result<Manifest, ManifestError> {
        collect::manifest(&self.handle()).await
    }
}
