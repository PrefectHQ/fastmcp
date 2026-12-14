//! Forward calls to a server running in the same process.
use fastmcp::{
    FastMCP,
    client::{Client, ClientError},
    create_proxy, tool, tools,
};

/// Echo the message from the original server.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn echo(message: String) -> String {
    format!("Original server echoes: {message}")
}

async fn server() -> Result<FastMCP, ClientError> {
    let original = FastMCP::new("OriginalEchoServer").tools(tools![echo]);
    Ok(create_proxy(Client::connect(&original).await?))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    Ok(server().await?.run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use serde_json::json;

    #[tokio::test]
    async fn forwards_to_original_server() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server().await?).await?;

        let result = client.call_tool("echo", json!({"message":"Hello"})).await?;
        assert_eq!(result.text(), Some("Original server echoes: Hello"));
        Ok(client.close().await?)
    }
}
