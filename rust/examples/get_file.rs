//! Embed a local file without exposing arbitrary paths to callers.
use fastmcp::{FastMCP, tool, tools, tools::File};

/// Get the build manifest used by this example.
#[tool(read_only)]
fn get_test_file_from_server() -> File {
    File::new(
        "Cargo.toml",
        include_bytes!("Cargo.toml").to_vec(),
        "text/plain",
    )
}

fn server() -> FastMCP {
    FastMCP::new("File Demo").tools(tools![get_test_file_from_server])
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
    async fn embeds_the_manifest() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let result = client
            .call_tool("get_test_file_from_server", json!({}))
            .await?;
        let block = serde_json::to_value(&result.raw().content)?;
        assert_eq!(block[0]["resource"]["uri"], "file:///Cargo.toml");
        assert_eq!(block[0]["resource"]["mimeType"], "text/plain");
        assert!(block[0]["resource"]["blob"].is_string());
        Ok(client.close().await?)
    }
}
