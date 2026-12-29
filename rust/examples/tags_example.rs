//! Classify an `OpenAPI` catalog with ordered tag rules.
//! The base URL is a placeholder. Inspect the generated tools and resources locally.
use fastmcp::FastMCP;
use fastmcp_openapi::{Kind, OpenApi, RouteMap, from_openapi};
use serde_json::{Value, json};

fn operation(id: &str, tags: &[&str]) -> Value {
    json!({"operationId":id,"tags":tags,"responses":{"200":{"description":"OK"}}})
}

fn server() -> Result<FastMCP, fastmcp_openapi::Error> {
    let spec = json!({
    "openapi":"3.1.0",
    "info":{"title":"Tag routing","version":"1"},
    "paths":{
    "/admin/users":{"get":operation("manage_users",&["admin","users"])},
    "/users":{"get":operation("list_users",&["users"])},
    "/admin/logs":{"get":operation("logs",&["admin"])}
    }});
    let options = OpenApi::new("https://example.invalid")
        .route(
            RouteMap::new(Kind::Tool)
                .require_tag("admin")
                .require_tag("users"),
        )
        .route(
            RouteMap::new(Kind::Resource)
                .method("GET")
                .require_tag("users"),
        )
        .route(RouteMap::new(Kind::Exclude));
    from_openapi(spec, options)
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    Ok(server()?.run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;

    #[tokio::test]
    async fn requires_both_admin_and_users_tags() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()?).await?;

        let tools = client.list_tools().await?;
        assert_eq!(tools.len(), 1);
        assert_eq!(tools[0].name, "manage_users");
        assert_eq!(client.list_resources().await?.len(), 1);
        Ok(client.close().await?)
    }
}
