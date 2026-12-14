//! The tools the suite's `tasks-*` scenarios call, with the modes Python
//! `FastMCP`'s conformance server gives them.

use std::time::Duration;

use fastmcp::{
    Context, ProtocolError,
    elicitation::{Elicitation, InputRequired},
    protocol::{ElicitRequest, ElicitRequestParams, ElicitResult, InputRequest},
    tool,
    tools::{TaskConfig, Tool, ToolError},
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

/// A tool that never runs as a task.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro passes each argument by value"
)]
fn greet(name: String) -> String {
    format!("Hello, {name}!")
}

/// Waits for `seconds`, so a cancel can land while it runs.
#[tool(task)]
async fn slow_compute(seconds: Option<f64>, label: Option<String>) -> String {
    let seconds = seconds.unwrap_or(1.0);
    tokio::time::sleep(Duration::try_from_secs_f64(seconds).unwrap_or_default()).await;
    format!(
        "Computed {} after {seconds} seconds",
        label.unwrap_or_default()
    )
}

/// Completes with a tool error.
#[tool(task = TaskConfig::required())]
async fn failing_job() -> Result<String, ToolError> {
    tokio::time::sleep(Duration::from_secs(1)).await;
    Err(ToolError::new("This job intentionally fails for testing"))
}

/// Fails with a protocol error.
#[tool(task)]
fn protocol_error_job() -> Result<String, ProtocolError> {
    Err(ProtocolError::internal(
        "Protocol-level failure for testing",
    ))
}

#[derive(Deserialize, JsonSchema, Default)]
struct Confirmation {
    confirmation: String,
}

/// Waits for one answer before it deletes the file.
#[tool(task)]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro passes each argument by value"
)]
fn confirm_delete(ctx: &Context, filename: String) -> Result<String, ToolError> {
    let message = format!("Confirm deletion of {filename}?");
    let answer = match ctx.elicit::<Confirmation>("confirm", message)? {
        Elicitation::Accept(answer) => answer.confirmation,
        Elicitation::Decline | Elicitation::Cancel => String::new(),
    };
    Ok(format!("Deleted {filename}: {answer}"))
}

/// A form that asks for one string, `field`.
fn ask_for(message: &str, field: &str) -> Result<InputRequest, ToolError> {
    let schema = json!({
        "type": "object",
        "properties": { field: { "type": "string" } },
        "required": [field],
    });
    Ok(InputRequest::Elicitation(ElicitRequest::new(
        ElicitRequestParams::FormElicitationParams {
            meta: None,
            message: message.to_owned(),
            requested_schema: serde_json::from_value(schema)?,
        },
    )))
}

/// The string `field` of an answer's form.
fn field(answer: &ElicitResult, field: &str) -> String {
    let value = answer.content.as_ref().and_then(|form| form.get(field));
    value
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .to_owned()
}

/// Waits for answers to two questions asked at once.
#[tool(task)]
fn multi_input(ctx: &Context) -> Result<String, ToolError> {
    let first = ctx.input_response::<ElicitResult>("first");
    let second = ctx.input_response::<ElicitResult>("second");
    let (Some(first), Some(second)) = (first, second) else {
        return Err(ToolError::input_required(InputRequired::new([
            ("first".to_owned(), ask_for("First question?", "first")?),
            ("second".to_owned(), ask_for("Second question?", "second")?),
        ])));
    };
    Ok(format!(
        "Answers: {}, {}",
        field(&first, "first"),
        field(&second, "second")
    ))
}

#[derive(Deserialize, JsonSchema, Default)]
struct UserName {
    name: String,
}

/// Asks for a name, then runs as a task.
#[tool(task = TaskConfig::required())]
fn test_tool_with_task(ctx: &Context) -> Result<String, ToolError> {
    let name = match ctx.elicit::<UserName>("user_name", "What is your name?")? {
        Elicitation::Accept(answer) => answer.name,
        Elicitation::Decline | Elicitation::Cancel => String::new(),
    };
    Ok(format!("Task completed for {name}"))
}

/// Every tool above.
pub(crate) fn tools() -> Vec<Tool> {
    fastmcp::tools![
        greet,
        slow_compute,
        failing_job,
        protocol_error_job,
        confirm_delete,
        multi_input,
        test_tool_with_task,
    ]
}
