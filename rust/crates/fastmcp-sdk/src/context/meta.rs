//! What a client declared in a request's `_meta`.

use super::Context;
use crate::protocol::JsonObject;

impl Context {
    /// The `client_id` the client put in the request's `_meta`, as Python
    /// `FastMCP`'s `client_id` reads it, or `None` when it put none.
    ///
    /// It is a label the client chooses and not an identity: any client can
    /// send any value.  The OAuth client a token was issued to is
    /// [`AccessToken::client_id`](crate::AccessToken::client_id).
    pub fn client_id(&self) -> Option<&str> {
        self.meta().get("client_id")?.as_str()
    }

    /// The settings the client declared for the MCP extension `id`, such
    /// as `"io.modelcontextprotocol/ui"`, or `None` when it did not declare
    /// the extension.  A client that declares an extension with no settings
    /// gets an empty object.  A 2026-07-28 client repeats its capabilities
    /// with every request, so this is per request.
    pub fn client_extension(&self, id: &str) -> Option<JsonObject> {
        self.client_capabilities().extensions?.remove(id)
    }

    /// Whether the client declared the MCP extension `id`.
    pub fn client_supports_extension(&self, id: &str) -> bool {
        self.client_extension(id).is_some()
    }
}
