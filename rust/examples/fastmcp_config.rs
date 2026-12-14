//! Serve the build configuration as a resource alongside two tools.
//! Cargo selects the dependencies. Set `FASTMCP_TRANSPORT=http` to serve HTTP.
use fastmcp::{FastMCP, resource, resources, tool, tools};

/// Echo the provided text.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn echo(text: String) -> String {
    format!("You said: {text}")
}

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

/// The Cargo package manifest.
#[resource("config://example")]
fn get_example_config() -> &'static str {
    include_str!("Cargo.toml")
}

fn server() -> FastMCP {
    FastMCP::new("Config Example Server")
        .tools(tools![echo, add])
        .resources(resources![get_example_config])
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
    async fn serves_configuration_and_tools() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let config = client.read_resource("config://example").await?;
        assert_eq!(
            serde_json::to_value(config.contents)?[0]["text"],
            include_str!("Cargo.toml")
        );
        assert_eq!(
            client
                .call_tool("add", json!({"a":2,"b":3}))
                .await?
                .data::<i64>()?,
            5
        );
        assert_eq!(
            client.call_tool("echo", json!({"text":"hi"})).await?.text(),
            Some("You said: hi")
        );
        Ok(client.close().await?)
    }
}
