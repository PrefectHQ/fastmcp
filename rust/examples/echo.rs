//! Echo a message as a tool, a resource template, or a prompt.
use fastmcp::{FastMCP, prompt, prompts, resource, resources, tool, tools};

/// Echo the input text.
#[tool]
fn echo_tool(text: String) -> String {
    text
}

/// A fixed greeting.
#[resource("echo://static")]
fn echo_resource() -> &'static str {
    "Echo!"
}

/// Echo the text from the URI.
#[resource("echo://{text}")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn echo_template(text: String) -> String {
    format!("Echo: {text}")
}

/// Ask the model to respond to the supplied text.
#[prompt]
fn echo(text: String) -> String {
    text
}

fn server() -> FastMCP {
    FastMCP::new("Echo Server")
        .tools(tools![echo_tool])
        .resources(resources![echo_resource, echo_template])
        .prompts(prompts![echo])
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
    async fn echoes_through_each_component() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        assert_eq!(
            client
                .call_tool("echo_tool", json!({"text":"hi"}))
                .await?
                .text(),
            Some("hi")
        );
        let fixed = client.read_resource("echo://static").await?;
        assert_eq!(serde_json::to_value(fixed.contents)?[0]["text"], "Echo!");
        let template = client.read_resource("echo://hi").await?;
        assert_eq!(
            serde_json::to_value(template.contents)?[0]["text"],
            "Echo: hi"
        );
        let prompt = client.get_prompt("echo", json!({"text":"hi"})).await?;
        assert_eq!(
            serde_json::to_value(prompt.messages)?[0]["content"]["text"],
            "hi"
        );
        Ok(client.close().await?)
    }
}
