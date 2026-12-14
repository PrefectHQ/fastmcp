//! Validate a nested request before processing it.
use fastmcp::{FastMCP, Json, tool, tools, tools::ToolError};
use schemars::JsonSchema;
use serde::Deserialize;

#[derive(Deserialize, JsonSchema)]
struct Shrimp {
    #[schemars(length(max = 10))]
    name: String,
}

#[derive(Deserialize, JsonSchema)]
struct ShrimpTank {
    shrimp: Vec<Shrimp>,
}

/// List the shrimp in the tank, followed by up to ten additional names.
#[tool]
fn name_shrimp(
    tank: ShrimpTank,
    #[schemars(length(max = 10))] extra_names: Vec<String>,
) -> Result<Json<Vec<String>>, ToolError> {
    if extra_names.len() > 10 {
        return Err(ToolError::new("at most ten extra names"));
    }
    if tank.shrimp.iter().any(|s| s.name.chars().count() > 10) {
        return Err(ToolError::new(
            "shrimp names must have at most ten characters",
        ));
    }
    Ok(Json(
        tank.shrimp
            .into_iter()
            .map(|s| s.name)
            .chain(extra_names)
            .collect(),
    ))
}

fn server() -> FastMCP {
    FastMCP::new("Shrimp Tank").tools(tools![name_shrimp])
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
    async fn rejects_long_names_and_collects_the_rest() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let args = json!({"tank":{"shrimp":[{"name":"Bud"}]},"extra_names":["Bob"]});
        let result = client.call_tool("name_shrimp", args).await?;
        assert_eq!(result.data::<Vec<String>>()?, ["Bud", "Bob"]);
        let invalid = json!({"tank":{"shrimp":[{"name":"Far too long"}]},"extra_names":[]});
        assert!(client.call_tool("name_shrimp", invalid).await.is_err());
        Ok(client.close().await?)
    }
}
