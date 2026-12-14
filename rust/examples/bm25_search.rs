//! Find tools using a natural-language query ranked by BM25.
use fastmcp::{
    FastMCP, Json, tool, tools,
    tools::ToolError,
    transforms::{Bm25Search, SearchOptions},
};

#[path = "search/catalog.rs"]
mod catalog;

/// List the files embedded in this example.
#[tool(read_only)]
fn list_files() -> Json<Vec<String>> {
    Json(vec!["Cargo.toml".into()])
}

/// Read a file from the embedded catalog.
#[tool(read_only)]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn read_file(path: String) -> Result<&'static str, ToolError> {
    match path.as_str() {
        "Cargo.toml" => Ok(include_str!("Cargo.toml")),
        _ => Err(ToolError::new("unknown file")),
    }
}

fn server() -> FastMCP {
    let options = SearchOptions::new()
        .max_results(5)
        .always_visible(["list_files"]);
    catalog::catalog()
        .tools(tools![list_files, read_file])
        .add_transform(Bm25Search::new(options))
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

        let visible = client.list_tools().await?;
        assert_eq!(visible.len(), 3);
        assert!(visible.iter().any(|tool| tool.name == "list_files"));
        let files = client.call_tool("list_files", json!({})).await?;
        assert_eq!(files.data::<Vec<String>>()?, ["Cargo.toml"]);
        let found = client
            .call_tool_raw("search_tools", json!({"query":"count words"}))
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
