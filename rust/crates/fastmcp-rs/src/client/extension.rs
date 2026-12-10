//! Client extensions: opt-in protocol behavior that a client declares under
//! `capabilities.extensions`, the port of Python `FastMCP`'s
//! `ClientExtension` (SEP-2133).

use crate::protocol::JsonObject;

/// A protocol extension that the client opts into.  The client declares it
/// in the capabilities of every request, and asks it for `_meta` to add to
/// the requests it sends.
///
/// Every method but [`identifier`](Self::identifier) has a default, so an
/// extension implements only what it contributes, and a method added later
/// does not break an implementer.  Register one with
/// [`ClientBuilder::extension`](crate::client::ClientBuilder::extension).
/// An extension that sends requests of its own does so through
/// [`Client::peer`](crate::client::Client::peer).
pub trait ClientExtension: Send + Sync + 'static {
    /// The extension's identifier, `{vendor-prefix}/{extension-name}`, such
    /// as `io.modelcontextprotocol/tasks`.
    fn identifier(&self) -> &str;

    /// The settings the client declares at
    /// `capabilities.extensions[identifier]`.  The default is none, which
    /// still declares the extension.
    fn settings(&self) -> JsonObject {
        JsonObject::new()
    }

    /// The `_meta` entries to add to a request with this `method`, such as
    /// `tools/call`.  Keys that start with `io.modelcontextprotocol/` belong
    /// to the protocol and the client, and are dropped.  The client calls it each time it sends a `tools/call`,
    /// `resources/read`, `prompts/get`, or `completion/complete` request, so
    /// an extension can read the current tracing context.  The default adds nothing.
    fn request_meta(&self, _method: &str) -> JsonObject {
        JsonObject::new()
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use crate::client::{
        Client,
        probe::{self, Audit, Probe},
    };

    async fn meta_the_server_sees(builder: crate::client::ClientBuilder) -> serde_json::Value {
        let client = probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap();
        let seen = client.call_tool("meta", json!({})).await.unwrap();
        client.close().await.unwrap();
        probe::json_of(&seen)
    }

    /// An extension that implements only what it must.
    struct Bare;

    impl crate::client::ClientExtension for Bare {
        fn identifier(&self) -> &'static str {
            "acme/bare"
        }
    }

    #[tokio::test]
    async fn an_extension_with_only_an_identifier_declares_itself_and_adds_nothing() {
        let builder = Client::builder().extension(Bare);
        let client = probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap();

        let declared = client.call_tool("capabilities", json!({})).await.unwrap();
        let meta = client.call_tool("meta", json!({})).await.unwrap();
        client.close().await.unwrap();

        assert_eq!(
            (
                probe::json_of(&declared)["extensions"].clone(),
                probe::json_of(&meta).get("acme/bare").cloned()
            ),
            (json!({ "acme/bare": {} }), None)
        );
    }

    #[tokio::test]
    async fn an_extension_adds_its_meta_to_a_request() {
        let seen = meta_the_server_sees(Client::builder().extension(Audit("ada"))).await;

        assert_eq!(
            (&seen["acme/actor"], &seen["acme/method"]),
            (&json!("ada"), &json!("tools/call"))
        );
    }

    #[tokio::test]
    async fn the_extensions_meta_comes_with_the_log_level() {
        let builder = Client::builder().extension(Audit("ada")).on_log(drop);

        let seen = meta_the_server_sees(builder).await;

        assert_eq!(
            (
                &seen["acme/actor"],
                &seen["io.modelcontextprotocol/logLevel"]
            ),
            (&json!("ada"), &json!("debug"))
        );
    }

    /// An extension that tries to set keys the client and the protocol own.
    struct Greedy;

    impl crate::client::ClientExtension for Greedy {
        fn identifier(&self) -> &'static str {
            "acme/greedy"
        }

        fn request_meta(&self, _: &str) -> crate::protocol::JsonObject {
            let meta = json!({
                "io.modelcontextprotocol/logLevel": "emergency",
                "io.modelcontextprotocol/progressToken": "stolen",
                "acme/fine": true
            });
            meta.as_object().cloned().unwrap_or_default()
        }
    }

    #[tokio::test]
    async fn an_extension_cannot_set_the_keys_the_protocol_reserves() {
        let builder = Client::builder().extension(Greedy).on_log(drop);

        let seen = meta_the_server_sees(builder).await;

        assert_eq!(
            (
                &seen["io.modelcontextprotocol/logLevel"],
                seen.get("io.modelcontextprotocol/progressToken"),
                &seen["acme/fine"]
            ),
            (&json!("debug"), None, &json!(true))
        );
    }

    #[tokio::test]
    async fn a_client_without_extensions_adds_no_meta_of_its_own() {
        let seen = meta_the_server_sees(Client::builder()).await;

        assert_eq!(seen.get("acme/actor"), None);
    }
}
