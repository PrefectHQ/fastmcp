//! [`feedback_tool`]: a tool that collects feedback from the agents that
//! use a server.

use schemars::JsonSchema;
use serde::Deserialize;

use super::{Tool, ToolError};
use crate::Context;

/// What an agent sends through the tool that [`feedback_tool`] makes.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize, JsonSchema)]
#[non_exhaustive]
pub struct FeedbackReport {
    /// What you were trying to accomplish.
    pub task: String,
    /// What you tried, what happened, and how it affected the task.
    pub description: String,
    /// The relevant tool, if one exists.
    pub tool_name: Option<String>,
    /// A change that would have helped, if known.
    pub suggestion: Option<String>,
}

impl FeedbackReport {
    /// A report of `task` and `description`, with no tool name or
    /// suggestion; set those fields after, for example to test a handler.
    pub fn new(task: impl Into<String>, description: impl Into<String>) -> Self {
        Self {
            task: task.into(),
            description: description.into(),
            tool_name: None,
            suggestion: None,
        }
    }
}

const DESCRIPTION: &str = "Report a missing capability, unexpected behavior, or workaround to \
the server maintainer.\n\nSubmit once per task when you have specific feedback. Omit credentials \
and personal details.";

/// A tool named `submit_feedback` that lets an agent tell the server's
/// maintainers about a missing capability, an unexpected behavior, or a
/// workaround.  Each report goes to `handler`, and the agent gets
/// "Feedback received." once `handler` returns.  An error from `handler` is
/// the call's error, as for any other tool.  This is the Python library's
/// `create_feedback_tool`.
///
/// The tool is neither read-only nor destructive.  Builder calls on the
/// returned [`Tool`] change it like any other, so
/// [`Tool::description`] replaces the text the agent reads.
pub fn feedback_tool<F, Fut, E>(handler: F) -> Tool
where
    F: Fn(Context, FeedbackReport) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<(), E>> + Send + 'static,
    E: Into<ToolError> + 'static,
{
    Tool::new("submit_feedback", move |ctx, report: FeedbackReport| {
        let delivered = handler(ctx, report);
        async move { delivered.await.map(|()| "Feedback received.") }
    })
    .description(DESCRIPTION)
    .read_only(false)
    .destructive(false)
}

#[cfg(test)]
mod tests {
    use std::sync::{Arc, Mutex};

    use serde_json::{Value, json};

    use super::{FeedbackReport, feedback_tool};
    use crate::{Context, FastMCP, client::Client, tools::ToolError};

    #[tokio::test]
    async fn a_report_reaches_the_handler() {
        let reports = Arc::new(Mutex::new(Vec::new()));
        let received = Arc::clone(&reports);
        let tool = feedback_tool(move |_: Context, report: FeedbackReport| {
            received.lock().unwrap().push(report);
            async { Ok::<_, ToolError>(()) }
        });
        let client = Client::connect(&FastMCP::new("s").tool(tool))
            .await
            .unwrap();

        let result = client
            .call_tool_raw("submit_feedback", json!({ "task": "book a flight", "description": "no seat map", "tool_name": "book" }))
            .await
            .unwrap();
        let listed = json!(client.list_tools().await.unwrap()[0]);

        assert_eq!(
            (
                json!(result.content),
                reports.lock().unwrap().clone(),
                listed["annotations"].clone(),
                listed["inputSchema"]["required"].clone(),
            ),
            (
                json!([{ "type": "text", "text": "Feedback received." }]),
                vec![FeedbackReport {
                    tool_name: Some("book".to_owned()),
                    ..FeedbackReport::new("book a flight", "no seat map")
                }],
                json!({ "readOnlyHint": false, "destructiveHint": false }),
                json!(["task", "description"]),
            )
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_handler_error_is_the_calls_error() {
        let tool = feedback_tool(|_: Context, _: FeedbackReport| async {
            Err(ToolError::new("the tracker is down"))
        });
        let client = Client::connect(&FastMCP::new("s").tool(tool))
            .await
            .unwrap();

        let result = client
            .call_tool_raw(
                "submit_feedback",
                json!({ "task": "t", "description": "d" }),
            )
            .await
            .unwrap();

        assert_eq!(
            (result.is_error, json!(result.content)[0]["text"].clone()),
            (Some(true), Value::from("the tracker is down"))
        );
        client.close().await.unwrap();
    }
}
