//! Local SMS outbox. Messages stay in memory and never leave this process.
use fastmcp::{FastMCP, State, tool, tools};
use std::sync::Arc;
use tokio::sync::Mutex;

type Outbox = Arc<Mutex<Vec<String>>>;

/// Queue a message locally without sending an SMS.
#[tool]
async fn textme(State(messages): State<Outbox>, text_content: String) -> String {
    let mut messages = messages.lock().await;
    messages.push(text_content);
    format!("Queued message {}", messages.len())
}

/// List messages in the local outbox.
#[tool]
async fn outbox(State(messages): State<Outbox>) -> String {
    messages.lock().await.join("\n")
}

fn server() -> FastMCP {
    FastMCP::new("Text me")
        .state(Outbox::default())
        .tools(tools![textme, outbox])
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
    async fn text_me_client() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;
        let result = client
            .call_tool("textme", json!({"text_content":"Meet at noon"}))
            .await?;
        assert_eq!(result.text(), Some("Queued message 1"));
        let result = client.call_tool("outbox", json!({})).await?;
        assert_eq!(result.text(), Some("Meet at noon"));

        client.close().await?;
        Ok(())
    }
}
