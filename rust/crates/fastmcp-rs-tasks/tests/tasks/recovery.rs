//! A provider's malformed response or a missing execution must never
//! leave the client waiting for work that cannot finish.

use crate::harness;

use fastmcp::{
    Context, FastMCP,
    middleware::RequestError,
    protocol::{self, CallToolResponse, CreateTaskResult, InputRequiredResult, Task, TaskStatus},
    providers::Provider,
    tools::TaskConfig,
};
use fastmcp_tasks::TasksExtension;
use harness::{connect, settle, start};
use rstest::rstest;
use serde_json::json;

struct Reply(CallToolResponse);
impl Provider for Reply {
    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        let tool = protocol::Tool::new("report", "Generate a report", std::sync::Arc::default());
        std::future::ready(Ok(vec![tool]))
    }
    fn tool_task_config(
        &self,
        _: &str,
        _: &Context,
    ) -> impl Future<Output = Option<TaskConfig>> + Send {
        std::future::ready(Some(TaskConfig::optional()))
    }
    fn call_tool(
        &self,
        _: protocol::CallToolRequestParams,
        _: Context,
    ) -> impl Future<Output = Result<Option<CallToolResponse>, RequestError>> + Send {
        std::future::ready(Ok(Some(self.0.clone())))
    }
}

fn nested_task() -> CallToolResponse {
    let now = "2026-01-01T00:00:00Z";
    CreateTaskResult::new(Task::new("nested", TaskStatus::Working, now, now)).into()
}

#[rstest]
#[case::nested(
    nested_task(),
    "The tool answered a call that runs as a task with another task."
)]
#[case::empty(InputRequiredResult::new(None,None).into(),"The tool ended a round of a background task without asking for input.")]
#[tokio::test]
async fn an_unusable_provider_answer_fails_the_task(
    #[case] reply: CallToolResponse,
    #[case] message: &str,
) {
    let mcp = FastMCP::new("s")
        .add_provider(Reply(reply), None)
        .extension(TasksExtension::new());
    let client = connect(&mcp).await;
    let id = start(&client, "report", json!({})).await;

    let task = settle(&client, &id).await;

    assert_eq!(task["status"], "failed");
    assert_eq!(task["error"]["message"], message);
}
