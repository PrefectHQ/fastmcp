//! Offer versioned tools, prompts, and resources together.
//! The tests also build a server with only the legacy versions visible.
use fastmcp::{FastMCP, prompt, prompts, resource, resources, tool, tools};

/// Add two numbers.
#[tool(name = "calculate", version = "1.0")]
fn calculate_v1(x: i64, y: i64) -> i64 {
    x + y
}

/// Add two or three numbers.
#[tool(name = "calculate", version = "2.0")]
fn calculate_v2(x: i64, y: i64, #[serde(default)] z: i64) -> i64 {
    x + y + z
}

/// Legacy configuration.
#[resource("config://app", version = "1.0")]
fn config_v1() -> &'static str {
    r#"{"format":"legacy"}"#
}

/// Current configuration.
#[resource("config://app", version = "2.0")]
fn config_v2() -> &'static str {
    r#"{"format":"modern","telemetry":true}"#
}

/// Request a summary.
#[prompt(name = "summarize", version = "1.0")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn summarize_v1(text: String) -> String {
    format!("Summarize {text}")
}

/// Request a summary with an optional style.
#[prompt(name = "summarize", version = "2.0")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn summarize_v2(text: String, style: Option<String>) -> String {
    format!(
        "Write a {} summary of {text}",
        style.as_deref().unwrap_or("concise")
    )
}

fn server() -> FastMCP {
    FastMCP::new("Versioned API")
        .tools(tools![calculate_v1, calculate_v2])
        .resources(resources![config_v1, config_v2])
        .prompts(prompts![summarize_v1, summarize_v2])
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use fastmcp::versions::{VersionFilter, VersionSpec};
    use fastmcp::{client::ClientExtension, protocol::JsonObject};
    use serde_json::json;

    struct Pin(&'static str);
    impl ClientExtension for Pin {
        fn identifier(&self) -> &'static str {
            "example/version"
        }

        fn request_meta(&self, _: &str) -> JsonObject {
            JsonObject::from_iter([("fastmcp".to_owned(), json!({"version":self.0}))])
        }
    }

    #[tokio::test]
    async fn client_can_request_legacy_settings() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::builder()
            .extension(Pin("1.0"))
            .connect(&server())
            .await?;
        let settings = client.read_resource("config://app").await?;
        assert_eq!(
            json!(settings.contents)[0]["text"],
            r#"{"format":"legacy"}"#
        );
        Ok(client.close().await?)
    }

    #[tokio::test]
    async fn offers_both_versions_and_defaults_to_latest() -> Result<(), Box<dyn std::error::Error>>
    {
        let client = Client::connect(&server()).await?;

        let listed = client.list_tools().await?;
        assert_eq!(
            json!(listed[0].meta)["fastmcp"]["versions"],
            json!(["2.0", "1.0"])
        );
        assert_eq!(
            client
                .call_tool("calculate", json!({"x":1,"y":2,"z":3}))
                .await?
                .data::<i64>()?,
            6
        );
        let legacy = Client::connect(
            &server().version_filter(VersionFilter::new(VersionSpec::default().lt("2"))),
        )
        .await?;
        assert_eq!(
            json!(legacy.list_tools().await?[0].meta)["fastmcp"]["version"],
            "1.0"
        );
        legacy.close().await?;
        Ok(client.close().await?)
    }
}
