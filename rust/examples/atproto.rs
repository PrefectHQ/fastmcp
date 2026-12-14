//! Search a local `ATProto` timeline and draft posts without publishing.
use fastmcp::{FastMCP, resource, resources, tool, tools};

const POSTS: [&str; 2] = ["Ada: Learning Rust", "Grace: Writing Go"];

/// Read the local profile.
#[resource("atproto://profile/status")]
fn status() -> &'static str {
    "@ada.example.com"
}

/// Read the local timeline.
#[resource("atproto://timeline")]
fn timeline() -> String {
    POSTS.join("\n")
}

/// List local notifications.
#[resource("atproto://notifications")]
fn notifications() -> &'static str {
    "Grace liked your post"
}

/// Search the local timeline.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the tool macro passes each argument as an owned value"
)]
fn search(query: String) -> String {
    let query = query.to_lowercase();
    POSTS
        .into_iter()
        .filter(|post| post.to_lowercase().contains(&query))
        .collect::<Vec<_>>()
        .join("\n")
}

/// Preview a draft without publishing.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the tool macro passes each argument as an owned value"
)]
fn post(text: String) -> String {
    format!("Draft: {text}")
}

fn server() -> FastMCP {
    FastMCP::new("ATProto")
        .resources(resources![status, timeline, notifications])
        .tools(tools![search, post])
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
    async fn atproto_client() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;
        let result = client.call_tool("search", json!({"query":"rust"})).await?;
        assert_eq!(result.text(), Some("Ada: Learning Rust"));
        let result = client.call_tool("post", json!({"text":"New post"})).await?;
        assert_eq!(result.text(), Some("Draft: New post"));
        let result = client
            .call_tool("search", json!({"query":"New post"}))
            .await?;
        assert_eq!(result.text(), Some(""));

        let page = client.read_resource("atproto://profile/status").await?;
        let content = json!(page.contents[0]);
        assert!(
            content["text"]
                .as_str()
                .is_some_and(|text| !text.is_empty())
        );
        let page = client.read_resource("atproto://timeline").await?;
        let content = json!(page.contents[0]);
        assert!(
            content["text"]
                .as_str()
                .is_some_and(|text| !text.is_empty())
        );
        let page = client.read_resource("atproto://notifications").await?;
        let content = json!(page.contents[0]);
        assert!(
            content["text"]
                .as_str()
                .is_some_and(|text| !text.is_empty())
        );
        client.close().await?;
        Ok(())
    }
}
