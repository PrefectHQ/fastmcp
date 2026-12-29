//! Submit a task and poll until it finishes or requests input.
use fastmcp::{
    client::{Client, ClientExtension},
    protocol::{
        CallToolRequestParams, CallToolResponse, GetTaskParams, TASKS_EXTENSION_ID, TaskStatus,
    },
};
use serde_json::{Value, json};
use std::time::Duration;

pub(super) struct Tasks;
impl ClientExtension for Tasks {
    fn identifier(&self) -> &str {
        TASKS_EXTENSION_ID
    }
}

pub(super) async fn start(
    client: &Client,
    name: &'static str,
    arguments: Value,
) -> Result<String, Box<dyn std::error::Error>> {
    let params =
        CallToolRequestParams::new(name).with_arguments(serde_json::from_value(arguments)?);
    let CallToolResponse::Task(created) = client.peer().call_tool_once(params).await? else {
        return Err("expected a task".into());
    };
    Ok(created.task.task_id)
}

pub(super) async fn settle(client: &Client, id: &str) -> Result<Value, Box<dyn std::error::Error>> {
    tokio::time::timeout(Duration::from_secs(10), async {
        loop {
            let task = serde_json::to_value(client.peer().get_task(GetTaskParams::new(id)).await?)?;
            if task["status"] != json!(TaskStatus::Working) {
                return Ok(task);
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await?
}
