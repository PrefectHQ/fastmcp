//! Provide YAML for text clients and structured data for other clients.
use fastmcp::{
    FastMCP, Json, tool, tools,
    tools::{Content, ToolError, ToolResult},
};
use serde_json::{Value, json};

fn with_yaml(data: Value) -> Result<ToolResult, ToolError> {
    Ok(ToolResult::new([Content::text(yaml_serde::to_string(&data)?)]).structured(data))
}

/// Serialize a record as YAML.
#[tool]
fn get_example_data() -> Result<ToolResult, ToolError> {
    with_yaml(json!({"name":"Test","value":123,"status":true}))
}

/// Use the default JSON serialization.
#[tool]
fn get_json_data() -> Json<Value> {
    Json(json!({"format":"json","data":[1,2,3]}))
}

fn server() -> FastMCP {
    FastMCP::new("Custom Serializer").tools(tools![get_example_data, get_json_data])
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
    async fn supports_both_yaml_and_structured_clients() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let result = client.call_tool("get_example_data", json!({})).await?;
        let data = result.data::<serde_json::Value>()?;
        assert_eq!(data["name"], "Test");
        assert_eq!(
            yaml_serde::from_str::<serde_json::Value>(result.text().ok_or("missing text")?)?,
            data
        );
        assert!(
            result
                .text()
                .is_some_and(|text| text.contains("name: Test"))
        );
        Ok(client.close().await?)
    }
}
