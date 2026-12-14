//! Let a tool-only client discover and render prompts.
use fastmcp::{FastMCP, prompt, prompts, transforms::PromptsAsTools};

/// Explain a programming concept.
#[prompt]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn explain_concept(concept: String) -> String {
    format!("Explain {concept} in simple terms with a definition, uses, and an example.")
}

/// Analyze code for potential issues.
#[prompt]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn analyze_code(code: String, language: Option<String>, focus: Option<String>) -> String {
    format!(
        "Analyze this {} code. Focus on {}.\n{code}",
        language.as_deref().unwrap_or("Rust"),
        focus.as_deref().unwrap_or("correctness")
    )
}

fn server() -> FastMCP {
    FastMCP::new("Prompt Tools Demo")
        .prompts(prompts![explain_concept, analyze_code])
        .add_transform(PromptsAsTools::new())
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
    async fn renders_a_prompt_using_a_tool() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let result = client
            .call_tool(
                "get_prompt",
                json!({"name":"explain_concept","arguments":{"concept":"ownership"}}),
            )
            .await?;
        let rendered: serde_json::Value =
            serde_json::from_str(result.text().ok_or("missing messages")?)?;
        assert_eq!(
            rendered["messages"][0]["content"],
            "Explain ownership in simple terms with a definition, uses, and an example."
        );
        Ok(client.close().await?)
    }
}
