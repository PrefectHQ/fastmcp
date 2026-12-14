//! Find tools using a regular expression.
use fastmcp::{
    FastMCP,
    transforms::{RegexSearch, SearchOptions},
};

#[path = "search/catalog.rs"]
mod catalog;

fn server() -> FastMCP {
    catalog::catalog().add_transform(RegexSearch::new(SearchOptions::new().max_results(3)))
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
    async fn discovers_and_invokes_a_tool() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        assert_eq!(client.list_tools().await?.len(), 2);
        let found = client
            .call_tool_raw("search_tools", json!({"pattern":"word_count"}))
            .await?;
        let results = found.structured_content.ok_or("missing results")?;
        let name = &results["result"][0]["name"];
        assert_eq!(name, "word_count");
        let result = client
            .call_tool(
                "call_tool",
                json!({"name":name,"arguments":{"text":"two words"}}),
            )
            .await?;
        assert_eq!(result.text(), Some("2"));
        Ok(client.close().await?)
    }
}
