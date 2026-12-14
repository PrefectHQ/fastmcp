//! List a scratch desktop so the example never reads personal files.
use fastmcp::{FastMCP, Json, State, resource, resources, resources::ResourceError, tool, tools};
use std::sync::Arc;
use tempfile::TempDir;

/// List files on the sample desktop.
#[resource("dir://desktop")]
fn desktop(State(dir): State<Arc<TempDir>>) -> Result<Json<Vec<String>>, ResourceError> {
    let mut names = std::fs::read_dir(dir.path())?
        .map(|entry| Ok(entry?.file_name().to_string_lossy().into_owned()))
        .collect::<std::io::Result<Vec<_>>>()?;
    names.sort();
    Ok(Json(names))
}

/// Greet a visitor.
#[resource("greeting://{name}")]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn get_greeting(name: String) -> String {
    format!("Hello, {name}!")
}

/// Add two integers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

fn server() -> std::io::Result<FastMCP> {
    let dir = tempfile::tempdir()?;
    std::fs::write(dir.path().join("notes.txt"), "Sample notes")?;
    Ok(FastMCP::new("Desktop")
        .state(Arc::new(dir))
        .resources(resources![desktop, get_greeting])
        .tools(tools![add]))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    Ok(server()?.run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use serde_json::json;

    #[tokio::test]
    async fn lists_only_the_demo_directory() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::connect(&server()?).await?;

        let dir = client.read_resource("dir://desktop").await?;
        assert_eq!(
            serde_json::to_value(dir.contents)?[0]["text"],
            r#"["notes.txt"]"#
        );
        let greeting = client.read_resource("greeting://Sam").await?;
        assert_eq!(
            serde_json::to_value(greeting.contents)?[0]["text"],
            "Hello, Sam!"
        );
        assert_eq!(
            client
                .call_tool("add", json!({"a":1,"b":2}))
                .await?
                .data::<i64>()?,
            3
        );
        Ok(client.close().await?)
    }
}
