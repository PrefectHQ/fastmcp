//! Show groups of tools on demand. Visibility changes are a UI convenience.
//! Use authorization checks for privileged operations.
use fastmcp::{Context, FastMCP, Json, tool, tools, tools::ToolError, visibility::Match};
use serde_json::{Value, json};

/// Look up a sample price.
#[tool(tags=["namespace:finance"])]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn get_market_data(symbol: String) -> Json<Value> {
    Json(json!({"symbol":symbol,"price":125}))
}

/// List sample users.
#[tool(tags=["namespace:admin"])]
fn list_users() -> Json<Vec<String>> {
    Json(vec!["Alice".into(), "Bob".into()])
}

/// Show the finance tools.
#[tool]
async fn activate_finance(ctx: Context) -> Result<&'static str, ToolError> {
    ctx.enable_components(Match::default().tags(["namespace:finance"]))
        .await?;
    Ok("Finance tools activated")
}

/// Show the admin tools.
#[tool]
async fn activate_admin(ctx: Context) -> Result<&'static str, ToolError> {
    ctx.enable_components(Match::default().tags(["namespace:admin"]))
        .await?;
    Ok("Admin tools activated")
}

/// Restore the default tool list.
#[tool]
async fn deactivate_all(ctx: Context) -> Result<&'static str, ToolError> {
    ctx.reset_visibility().await?;
    Ok("All namespaces deactivated")
}

fn server() -> FastMCP {
    FastMCP::new("Namespace activation")
        .tools(tools![
            get_market_data,
            list_users,
            activate_finance,
            activate_admin,
            deactivate_all
        ])
        .disable(Match::default().tags(["namespace:finance", "namespace:admin"]))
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
    async fn enables_one_group_then_restores_defaults() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        assert!(client.call_tool("list_users", json!({})).await.is_err());
        client.call_tool("activate_admin", json!({})).await?;
        assert_eq!(
            client
                .call_tool("list_users", json!({}))
                .await?
                .data::<Vec<String>>()?,
            ["Alice", "Bob"]
        );
        assert!(
            client
                .call_tool("get_market_data", json!({"symbol":"DEMO"}))
                .await
                .is_err()
        );
        client.call_tool("deactivate_all", json!({})).await?;
        assert!(client.call_tool("list_users", json!({})).await.is_err());
        Ok(client.close().await?)
    }
}
