//! Let a tool-only client list resources and read a resource template.
use fastmcp::{FastMCP, Json, resource, resources, transforms::ResourcesAsTools};
use serde_json::{Value, json};

/// Application settings.
#[resource("config://app")]
fn app_config() -> Json<Value> {
    Json(json!({"mode":"demo"}))
}

/// A sample profile for a user.
#[resource("user://{user_id}/profile")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn user_profile(user_id: String) -> Json<Value> {
    Json(json!({"user_id":user_id,"name":format!("User {user_id}")}))
}

fn server() -> FastMCP {
    FastMCP::new("Resource Tools Demo")
        .resources(resources![app_config, user_profile])
        .add_transform(ResourcesAsTools::new())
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
    async fn reads_a_template_using_a_tool() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()).await?;

        let result = client
            .call_tool("read_resource", json!({"uri":"user://42/profile"}))
            .await?;
        let profile: serde_json::Value =
            serde_json::from_str(result.text().ok_or("missing profile")?)?;
        assert_eq!(profile["user_id"], "42");
        Ok(client.close().await?)
    }
}
