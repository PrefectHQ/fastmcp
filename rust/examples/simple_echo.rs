//! The smallest echo server.
use fastmcp::{FastMCP, tool, tools};

/// Echo the input text.
#[tool]
fn echo(text: String) -> String {
    text
}

fn server() -> FastMCP {
    FastMCP::new("Echo Server").tools(tools![echo])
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
    async fn echoes_text() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;
        assert_eq!(
            client
                .call_tool("echo", json!({"text":"Hello"}))
                .await?
                .data::<String>()?,
            "Hello"
        );
        Ok(client.close().await?)
    }
}
