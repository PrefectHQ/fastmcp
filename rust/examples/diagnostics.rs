//! Exercise successful requests and deliberate errors for each component type.
use fastmcp::{
    FastMCP, prompt, prompts, prompts::PromptError, resource, resources, resources::ResourceError,
    tool, tools, tools::ToolError,
};

/// Check connectivity.
#[tool]
fn ping() -> &'static str {
    "pong"
}

/// Trigger a tool error.
#[tool]
fn fail_tool(message: Option<String>) -> Result<String, ToolError> {
    Err(ToolError::new(
        message.unwrap_or_else(|| "Intentional tool failure".into()),
    ))
}

/// Check server status.
#[resource("diag://status")]
fn status_resource() -> &'static str {
    "OK"
}

/// Check resource template arguments.
#[resource("diag://echo/{message}")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn echo_template(message: String) -> String {
    format!("Echo: {message}")
}

/// Trigger a resource error.
#[resource("diag://error")]
fn error_resource() -> Result<String, ResourceError> {
    Err(ResourceError::new("Intentional resource failure"))
}

/// Trigger an error with an explicit code.
#[resource("diag://error/{code}")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn error_template(code: String) -> Result<String, ResourceError> {
    Err(ResourceError::new(format!(
        "Intentional template failure {code}"
    )))
}

/// Render a greeting.
#[prompt]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn greet(name: Option<String>) -> String {
    format!("Hello, {}!", name.as_deref().unwrap_or("World"))
}

/// Trigger a prompt error.
#[prompt]
fn fail() -> Result<String, PromptError> {
    Err(PromptError::new("Intentional prompt failure"))
}

fn server() -> FastMCP {
    FastMCP::new("Diagnostics")
        .tools(tools![ping, fail_tool])
        .resources(resources![
            status_resource,
            echo_template,
            error_resource,
            error_template
        ])
        .prompts(prompts![greet, fail])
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
    async fn distinguishes_success_and_failure() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        assert_eq!(
            client.call_tool("ping", json!({})).await?.text(),
            Some("pong")
        );
        assert!(client.call_tool("fail_tool", json!({})).await.is_err());
        assert_eq!(
            client.read_resource("diag://status").await?.contents.len(),
            1
        );
        assert!(client.read_resource("diag://error").await.is_err());
        assert!(client.get_prompt("fail", json!({})).await.is_err());
        Ok(client.close().await?)
    }
}
