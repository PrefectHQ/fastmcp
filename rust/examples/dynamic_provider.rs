//! Resolve tools from a live catalog. Switch to weekend hours with `load_weekend`.
use fastmcp::{
    Context, FastMCP, State,
    middleware::RequestError,
    protocol::{CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, Tool},
    providers::Provider,
    tool, tools,
};
use serde_json::json;
use std::{collections::BTreeMap, sync::Arc};
use tokio::sync::RwLock;

#[derive(Clone)]
struct Catalog(Arc<RwLock<BTreeMap<&'static str, &'static str>>>);

impl Provider for Catalog {
    async fn list_tools(&self, _: &Context) -> Result<Vec<Tool>, RequestError> {
        let schema = Arc::new(fastmcp::protocol::JsonObject::from_iter([(
            "type".into(),
            json!("object"),
        )]));
        Ok(self
            .0
            .read()
            .await
            .keys()
            .map(|name| Tool::new(*name, format!("Look up {name}"), schema.clone()))
            .collect())
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        _: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        let catalog = self.0.read().await;
        Ok(catalog
            .get(params.name.as_ref())
            .map(|text| CallToolResult::success(vec![ContentBlock::text(*text)]).into()))
    }
}

/// Replace the weekday catalog with the weekend catalog.
#[tool]
async fn load_weekend(ctx: Context, State(catalog): State<Catalog>) -> &'static str {
    *catalog.0.write().await = BTreeMap::from([("pickup", "Saturday at noon")]);
    ctx.server().notify_tools_changed();
    "Weekend catalog loaded"
}

fn server() -> FastMCP {
    let catalog = Catalog(Arc::new(RwLock::new(BTreeMap::from([("hours", "9 to 5")]))));
    FastMCP::new("Dynamic catalog")
        .state(catalog.clone())
        .tools(tools![load_weekend])
        .add_provider(catalog, None)
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use serde_json::json;

    #[tokio::test]
    async fn reloads_the_catalog_without_restarting() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        assert_eq!(
            client.call_tool("hours", json!({})).await?.text(),
            Some("9 to 5")
        );
        client.call_tool("load_weekend", json!({})).await?;
        assert!(client.call_tool("hours", json!({})).await.is_err());
        assert_eq!(
            client.call_tool("pickup", json!({})).await?.text(),
            Some("Saturday at noon")
        );
        Ok(client.close().await?)
    }
}
