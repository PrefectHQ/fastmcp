//! A handler that calls another tool passes its error on with `?`, and an
//! extension that runs a call itself settles its error as the server does.

use std::io;

use rstest::rstest;
use serde_json::json;

use super::echo;
use crate::{
    Context, FastMCP, ProtocolError,
    client::{Client, ClientError},
    extension::{ServerExtension, ToolCallNext},
    middleware::RequestError,
    prompts::PromptError,
    protocol::{CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, JsonObject},
    resources::ResourceError,
    server::logs::Logs,
    tools::{self, ToolError},
};

/// What a middleware can tell about an error: its text, whether it is a
/// protocol error, and whether it has a cause.
fn shape(error: &RequestError) -> (String, Option<ProtocolError>, bool) {
    let protocol = error.as_protocol().cloned();
    (error.to_string(), protocol, error.cause().is_some())
}

fn message() -> RequestError {
    RequestError::new("refused")
}

fn protocol() -> RequestError {
    RequestError::protocol(ProtocolError::invalid_params("bad"))
}

fn unexpected() -> RequestError {
    io::Error::other("the disk is full").into()
}

fn through_tool(error: RequestError) -> RequestError {
    let error = ToolError::from(error);
    tools::error::complete(Err(error)).unwrap().unwrap_err()
}

fn through_prompt(error: RequestError) -> RequestError {
    PromptError::from(error).into()
}

fn through_resource(error: RequestError) -> RequestError {
    ResourceError::from(error).into()
}

#[rstest]
fn a_handler_error_made_from_a_request_error_keeps_its_kind(
    #[values(message, protocol, unexpected)] error: fn() -> RequestError,
    #[values(through_tool, through_prompt, through_resource)] handler: fn(
        RequestError,
    ) -> RequestError,
) {
    assert_eq!(shape(&handler(error())), shape(&error()));
}

#[test]
fn a_resource_error_with_a_message_is_not_a_protocol_error() {
    let error = RequestError::from(ResourceError::new("refused"));

    assert_eq!(shape(&error), shape(&message()));
}

/// A tool that calls the tool its arguments name, and passes on its
/// error.
fn relay() -> tools::Tool {
    tools::Tool::new("relay", |ctx: Context, arguments: JsonObject| async move {
        let name = arguments["to"].as_str().unwrap_or_default().to_owned();
        let params = CallToolRequestParams::new(name);
        let server = ctx.server().clone();
        server.call_tool(params, ctx).await?;
        Ok::<_, ToolError>("relayed")
    })
}

fn fails() -> tools::Tool {
    tools::Tool::new("fails", |_: Context, _: JsonObject| async {
        Err::<(), ToolError>(ToolError::new("the inner tool refused"))
    })
}

/// The outcome of a call as one comparable value: the content of a
/// result, or the text of a failure.
fn described(called: Result<CallToolResult, ClientError>) -> Result<Vec<ContentBlock>, String> {
    let result = called.map_err(|error| error.to_string())?;
    if result.is_error != Some(true) {
        return Ok(result.content);
    }
    let text = result.content[0].as_text().map(|text| text.text.as_str());
    Err(format!("{} (isError)", text.unwrap_or_default()))
}

#[rstest]
#[case::relays_a_result("echo", Ok(vec![ContentBlock::text("relayed")]))]
#[case::relays_a_failure("fails", Err("the inner tool refused (isError)"))]
#[case::relays_a_protocol_error("missing", Err("unknown tool: missing (-32602)"))]
#[tokio::test]
async fn a_tool_passes_on_another_tools_error_with_the_question_mark(
    #[case] to: &str,
    #[case] expected: Result<Vec<ContentBlock>, &str>,
) {
    let mcp = FastMCP::new("s").tool(echo()).tool(fails()).tool(relay());
    let client = Client::connect(&mcp).await.unwrap();

    let called = client.call_tool_raw("relay", json!({ "to": to })).await;
    client.close().await.unwrap();

    assert_eq!(described(called), expected.map_err(str::to_owned));
}

/// Runs each call itself and settles a failure into the response, as the
/// tasks extension does for a call it runs in the background.
struct Settles;

impl ServerExtension for Settles {
    fn identifier(&self) -> &'static str {
        "test.example/settles"
    }

    async fn intercept_tool_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: ToolCallNext,
    ) -> Result<CallToolResponse, RequestError> {
        let outcome = next.run(params, ctx.clone()).await;
        Ok(outcome.or_else(|error| error.into_tool_response(&ctx))?)
    }
}

fn unexpected_tool() -> tools::Tool {
    tools::Tool::new("unexpected", |_: Context, _: JsonObject| async {
        Err::<(), _>(io::Error::other("the disk is full"))
    })
}

#[rstest]
#[case::masked(
    true,
    "unexpected",
    Err("the tool failed with an unexpected error (isError)")
)]
#[case::unmasked(false, "unexpected", Err("the disk is full (isError)"))]
#[case::message(true, "fails", Err("the inner tool refused (isError)"))]
#[case::protocol(true, "missing", Err("unknown tool: missing (-32602)"))]
#[tokio::test]
async fn an_extension_settles_a_failed_call_as_the_server_does(
    #[case] mask: bool,
    #[case] name: &str,
    #[case] expected: Result<Vec<ContentBlock>, &str>,
) {
    let (logs, _guard) = Logs::capture();
    let mcp = FastMCP::new("s")
        .mask_error_details(mask)
        .tool(fails())
        .tool(unexpected_tool())
        .extension(Settles);
    let client = Client::connect(&mcp).await.unwrap();

    let called = client.call_tool_raw(name, json!({})).await;
    client.close().await.unwrap();

    let logged = logs
        .messages()
        .into_iter()
        .filter(|m| m.contains("unexpected error"));
    let logged = logged.count();
    assert_eq!(
        (described(called), logged),
        (
            expected.map_err(str::to_owned),
            usize::from(name == "unexpected")
        )
    );
}
