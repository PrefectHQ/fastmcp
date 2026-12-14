//! Exercise tools, prompts, and resources with an in-memory client.
use fastmcp::{FastMCP, prompt, prompts, resource, resources, tool, tools};

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

/// Greet someone by name.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn greet(name: String, greeting: Option<String>) -> String {
    format!("{}, {name}!", greeting.as_deref().unwrap_or("Hello"))
}

/// Describe the demo server.
#[resource("demo://info")]
fn server_info() -> &'static str {
    "This is the FastMCP Testing Demo server"
}

/// Welcome someone.
#[resource("demo://greeting/{name}")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn greeting_resource(name: String) -> String {
    format!("Welcome to FastMCP, {name}!")
}

/// Request a friendly greeting.
#[prompt]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn hello(name: Option<String>) -> String {
    format!(
        "Say hello to {} in a friendly way.",
        name.as_deref().unwrap_or("World")
    )
}

fn server() -> FastMCP {
    FastMCP::new("Testing Demo")
        .tools(tools![add, greet])
        .resources(resources![server_info, greeting_resource])
        .prompts(prompts![hello])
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
    async fn exercises_the_server_in_memory() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        assert_eq!(
            client
                .call_tool("add", json!({"a":2,"b":3}))
                .await?
                .data::<i64>()?,
            5
        );
        assert!(
            client
                .call_tool("add", json!({"a":"bad","b":3}))
                .await
                .is_err()
        );
        assert_eq!(
            client
                .call_tool("greet", json!({"name":"Sam"}))
                .await?
                .text(),
            Some("Hello, Sam!")
        );
        let greeting = client.read_resource("demo://greeting/Sam").await?;
        assert_eq!(
            serde_json::to_value(greeting.contents)?[0]["text"],
            "Welcome to FastMCP, Sam!"
        );
        let prompt = client.get_prompt("hello", json!({"name":"Sam"})).await?;
        assert_eq!(
            serde_json::to_value(prompt.messages)?[0]["content"]["text"],
            "Say hello to Sam in a friendly way."
        );
        Ok(client.close().await?)
    }
}
