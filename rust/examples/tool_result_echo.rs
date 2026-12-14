//! Attach timing and word counts to a structured result.
use fastmcp::{
    FastMCP, tool, tools,
    tools::{Content, ToolResult},
};
use serde_json::json;
use std::time::Instant;

/// Echo a message and describe the operation in metadata.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn echo(text: String) -> ToolResult {
    let start = Instant::now();
    let count = text.chars().count();
    let words = text.split_whitespace().count();
    ToolResult::new([Content::text(format!("Echoed: {text}"))])
        .structured(json!({"data":text,"length":count}))
        .meta(
            [
                ("word_count".into(), json!(words)),
                ("character_count".into(), json!(count)),
                (
                    "execution_time_ms".into(),
                    json!(start.elapsed().as_secs_f64() * 1000.0),
                ),
            ]
            .into_iter()
            .collect(),
        )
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
    async fn counts_unicode_characters() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let result = client.call_tool("echo", json!({"text":"hi 🌊"})).await?;
        assert_eq!(result.text(), Some("Echoed: hi 🌊"));
        assert_eq!(
            result.data::<serde_json::Value>()?,
            json!({"data":"hi 🌊","length":4})
        );
        let meta = serde_json::to_value(result.raw())?;
        assert_eq!(meta["_meta"]["word_count"], 2);
        assert_eq!(meta["_meta"]["character_count"], 4);
        assert!(meta["_meta"]["execution_time_ms"].is_number());
        Ok(client.close().await?)
    }
}
