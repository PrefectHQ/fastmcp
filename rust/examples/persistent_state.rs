//! Store named sessions on disk. Supply a storage directory as the first argument.
//! On an anonymous server, anyone who knows the session ID can access its data.
use fastmcp::{
    Context, FastMCP,
    sessions::{SessionId, SessionProvider},
    store::StoreError,
    tool, tools,
    tools::ToolError,
};
use fastmcp_store_file::FileStore;
use std::path::Path;

/// Save a value in a named session.
#[tool]
async fn set_value(
    ctx: Context,
    session_id: SessionId,
    key: String,
    value: String,
) -> Result<&'static str, ToolError> {
    ctx.get_session(&session_id)
        .await?
        .set(&key, value.into())
        .await?;
    Ok("Saved")
}

/// Look up a saved value.
#[tool]
async fn get_value(ctx: Context, session_id: SessionId, key: String) -> Result<String, ToolError> {
    let value = ctx.get_session(&session_id).await?.get(&key).await?;
    value
        .and_then(|v| v.as_str().map(str::to_owned))
        .ok_or_else(|| ToolError::new("missing key"))
}

fn server(path: &Path) -> Result<FastMCP, StoreError> {
    Ok(FastMCP::new("Persistent state")
        .session_store(FileStore::new(path)?)
        .add_provider(SessionProvider, None)
        .tools(tools![set_value, get_value]))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let path = std::env::args_os()
        .nth(1)
        .unwrap_or_else(|| ".fastmcp-sessions".into());
    Ok(server(Path::new(&path))?.run().await?)
}

#[cfg(test)]
mod tests {
    use super::server;
    use fastmcp::client::Client;
    use serde_json::json;

    #[tokio::test]
    async fn reads_a_value_after_reopening_the_store() -> Result<(), Box<dyn std::error::Error>> {
        let dir = tempfile::tempdir()?;
        let client = Client::connect(&server(dir.path())?).await?;

        let created = client.call_tool("create_session", json!({})).await?;
        let id = created.text().ok_or("missing session ID")?;
        client
            .call_tool(
                "set_value",
                json!({"session_id":id,"key":"name","value":"Sam"}),
            )
            .await?;
        client.close().await?;
        let client = Client::connect(&server(dir.path())?).await?;
        let result = client
            .call_tool("get_value", json!({"session_id":id,"key":"name"}))
            .await?;
        assert_eq!(result.text(), Some("Sam"));
        Ok(client.close().await?)
    }
}
