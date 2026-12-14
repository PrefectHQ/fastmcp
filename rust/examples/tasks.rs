//! Run a slow computation in an in-process worker.
use fastmcp::{
    Context, FastMCP, tool, tools,
    tools::{TaskConfig, ToolError},
};
use fastmcp_tasks::TasksExtension;
use std::time::Duration;

/// Wait for one to sixty seconds while reporting progress.
#[tool(task = TaskConfig::optional().poll_interval(Duration::from_millis(20)))]
async fn slow_computation(ctx: Context, label: String, duration: u32) -> Result<String, ToolError> {
    if !(1..=60).contains(&duration) {
        return Err(ToolError::new("duration must be between 1 and 60 seconds"));
    }
    for elapsed in 1..=duration {
        tokio::time::sleep(Duration::from_secs(1)).await;
        ctx.report_progress(f64::from(elapsed), Some(f64::from(duration)), Some(&label))
            .await;
    }
    Ok(format!("{label} finished after {duration}s"))
}

fn server() -> FastMCP {
    FastMCP::new("Background tasks")
        .tools(tools![slow_computation])
        .extension(TasksExtension::new().url("memory://"))
}

#[cfg(test)]
#[path = "tasks/client.rs"]
mod task_client;

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}

#[cfg(test)]
mod tests {
    use super::server;
    use super::task_client::{Tasks, settle, start};
    use fastmcp::client::Client;
    use serde_json::json;

    #[tokio::test]
    async fn runs_in_the_background() -> Result<(), Box<dyn std::error::Error>> {
        let client = Client::builder()
            .extension(Tasks)
            .connect(&server())
            .await?;

        let id = start(
            &client,
            "slow_computation",
            json!({"label":"Test","duration":1}),
        )
        .await?;
        let done = settle(&client, &id).await?;
        assert_eq!(
            done["result"]["content"][0]["text"],
            "Test finished after 1s"
        );
        Ok(client.close().await?)
    }
}
