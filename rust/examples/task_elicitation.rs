//! Pause a background task until the client supplies dinner preferences.
use fastmcp::{
    Context, FastMCP,
    elicitation::Elicitation,
    tool, tools,
    tools::{TaskConfig, ToolError},
};
use fastmcp_tasks::TasksExtension;
use schemars::JsonSchema;
use serde::Deserialize;
use std::time::Duration;

#[derive(Deserialize, JsonSchema)]
struct DinnerPrefs {
    cuisine: String,
    vegetarian: bool,
}

/// Collect preferences before starting work. The worker reruns the tool after input.
#[tool(task = TaskConfig::optional().poll_interval(Duration::from_millis(20)))]
fn plan_dinner(ctx: &Context) -> Result<String, ToolError> {
    let Elicitation::Accept(prefs) =
        ctx.elicit::<DinnerPrefs>("prefs", "What kind of dinner are you in the mood for?")?
    else {
        return Ok("Dinner cancelled!".into());
    };
    let veg = if prefs.vegetarian { "vegetarian " } else { "" };
    Ok(format!("Plan a {veg}{} dinner.", prefs.cuisine))
}

fn server() -> FastMCP {
    FastMCP::new("Task elicitation")
        .tools(tools![plan_dinner])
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
            .on_elicitation(|_| async {
                fastmcp::protocol::ElicitResult::new(fastmcp::protocol::ElicitationAction::Cancel)
            })
            .connect(&server())
            .await?;

        let id = start(&client, "plan_dinner", json!({})).await?;
        let waiting = settle(&client, &id).await?;
        assert_eq!(waiting["status"], "input_required");
        let key = waiting["inputRequests"]
            .as_object()
            .and_then(|object| object.keys().next())
            .ok_or("missing dinner preferences")?;
        let answer = json!({key.clone():{"action":"accept","content":{"cuisine":"Italian","vegetarian":true}}});
        client
            .peer()
            .update_task(fastmcp::protocol::UpdateTaskParams::new(
                &id,
                serde_json::from_value(answer)?,
            ))
            .await?;
        let done = settle(&client, &id).await?;
        assert_eq!(
            done["result"]["content"][0]["text"],
            "Plan a vegetarian Italian dinner."
        );
        Ok(client.close().await?)
    }
}
