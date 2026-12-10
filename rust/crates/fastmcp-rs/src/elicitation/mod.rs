//! Asking the client for input in the middle of a tool call.
//!
//! MCP 2026-07-28 has no session, so a tool cannot wait for an answer.
//! Instead [`Context::elicit`] ends the round with an input-required result,
//! the client answers and calls the tool again, and the handler runs from
//! the top.  On that run `elicit` returns the answer.  What the handler
//! stores with [`Context::set_request_state`] comes back on the next run
//! through [`Context::request_state`].

mod elicit;
#[cfg(test)]
pub(crate) mod raw;
pub(crate) mod state;

use std::sync::{MutexGuard, PoisonError};

use serde_json::{Value, json};

pub use self::{elicit::Elicitation, state::RequestStateKeyError};
use crate::{
    Context, ProtocolError, protocol,
    tools::{ToolError, ToolResult, error::complete},
};

/// The answer a client gets when its `requestState` does not open: it was
/// tampered with, sealed for another call, or it expired.
const INVALID_STATE: &str = "Invalid or expired requestState";

/// The requests a handler is waiting on.
///
/// [`Context::elicit`] returns one inside a [`ToolError`] when it needs to ask
/// the client.  A handler returns that error as it is.  An `InputRequired`
/// with no requests ends the round with only the sealed state, and the
/// client calls again after a short wait.
#[derive(Debug, Default)]
pub struct InputRequired {
    requests: protocol::InputRequests,
}

/// What the elicitation code tracks during one round of a request.
#[derive(Debug, Default)]
pub(crate) struct Round {
    /// The verified answers from this round and every earlier round.
    answers: protocol::InputResponses,
    /// The value for [`Context::request_state`].
    state: Option<Value>,
}

/// Runs a tool handler once, turning an input-required error into an
/// `InputRequiredResult` with a sealed `requestState`.
pub(crate) async fn drive<F, Fut>(
    ctx: &Context,
    call: F,
) -> Result<protocol::CallToolResponse, ProtocolError>
where
    F: Fn(Context) -> Fut + Send + Sync,
    Fut: Future<Output = Result<ToolResult, ToolError>> + Send,
{
    *round(ctx) = begin(ctx)?;
    match complete(call(ctx.clone()).await, ctx.mask_error_details()) {
        Ok(response) => response,
        Err(request) => Ok(input_required(ctx, request).into()),
    }
}

/// The round a request starts: the answers and state from its sealed
/// `requestState`, plus this request's responses to what that state asked.
/// Responses to anything else are ignored.
fn begin(ctx: &Context) -> Result<Round, ProtocolError> {
    let Some(sealed) = ctx.raw_request_state() else {
        return Ok(Round::default());
    };
    let opened = ctx.codec().open(sealed, &binding(ctx), state::now());
    let envelope = opened.ok_or_else(invalid_state)?;
    let mut answers = envelope.answers;
    let responses = ctx.raw_input_responses().into_iter().flatten();
    let asked = responses.filter(|(key, _)| envelope.asked.contains(*key));
    answers.extend(asked.map(|(key, value)| (key.clone(), value.clone())));
    Ok(Round {
        answers,
        state: envelope.state,
    })
}

fn invalid_state() -> ProtocolError {
    ProtocolError::invalid_params(INVALID_STATE)
}

/// The result that ends a round: the handler's requests, and a sealed state
/// that holds every answer so far and the handler's stored value.
fn input_required(ctx: &Context, request: InputRequired) -> protocol::InputRequiredResult {
    let ttl = u64::try_from(ctx.request_state_ttl().as_millis()).unwrap_or(u64::MAX);
    let round = round(ctx);
    let envelope = json!({
        "expires": state::now().saturating_add(ttl),
        "asked": request.requests.keys().collect::<Vec<_>>(),
        "answers": round.answers,
        "state": round.state,
    });
    let sealed = ctx.codec().seal(&envelope, &binding(ctx));
    let requests = (!request.requests.is_empty()).then_some(request.requests);
    protocol::InputRequiredResult::new(requests, Some(sealed))
}

/// The associated data a sealed state is bound to: the server, the method,
/// the tool, and the arguments.  State sealed for one call does not open
/// for another.
fn binding(ctx: &Context) -> Vec<u8> {
    let parts = [
        ctx.server_name(),
        "tools/call",
        ctx.component(),
        ctx.arguments_digest(),
    ];
    parts.join("\n").into_bytes()
}

fn round(ctx: &Context) -> MutexGuard<'_, Round> {
    ctx.round().lock().unwrap_or_else(PoisonError::into_inner)
}

#[cfg(test)]
mod tests {
    use rmcp::{
        model::{CallToolRequest, CallToolRequestParams, ClientRequest, ElicitResult, ErrorCode},
        service::ServiceError,
    };
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::{Value, json};

    use super::{Elicitation, INVALID_STATE, InputRequired, raw::Raw};
    use crate::{
        Context, FastMCP,
        client::{Client, ClientBuilder},
        protocol::{ElicitationAction, InputResponses},
        tools::{Tool, ToolError},
    };

    const KEY: &str = "a-request-state-key-of-32-bytes!";

    #[derive(Debug, Deserialize, JsonSchema)]
    struct Confirm {
        confirmed: bool,
    }

    #[derive(Deserialize, JsonSchema)]
    struct Args {}

    /// A tool that asks to confirm, and says what the client answered.
    fn ask(name: &str) -> Tool {
        Tool::new(name, |ctx: Context, _: Args| async move {
            Ok::<_, ToolError>(match ctx.elicit::<Confirm>("confirm", "Sure?")? {
                Elicitation::Accept(Confirm { confirmed }) => format!("confirmed: {confirmed}"),
                Elicitation::Decline => "declined".to_owned(),
                Elicitation::Cancel => "cancelled".to_owned(),
            })
        })
    }

    fn server(name: &str) -> FastMCP {
        FastMCP::new(name)
            .request_state_key(KEY)
            .tool(ask("ask"))
            .tool(ask("other"))
    }

    /// A client that answers every question with `action`, and confirms
    /// when it accepts.
    fn answering(action: ElicitationAction) -> ClientBuilder {
        Client::builder().on_elicitation(move |_| {
            let result =
                ElicitResult::new(action.clone()).with_content(json!({ "confirmed": true }));
            async move { result }
        })
    }

    async fn connect(mcp: &FastMCP) -> Client {
        answering(ElicitationAction::Accept)
            .connect(mcp)
            .await
            .unwrap()
    }

    /// One `tools/call`, with no rounds driven, as the JSON the server sent.
    async fn call(client: &Client, params: CallToolRequestParams) -> Result<Value, ServiceError> {
        let request = ClientRequest::CallToolRequest(CallToolRequest::new(params));
        let peer = client.connection().service().peer();
        let result = peer.send_request(request).await?;
        Ok(serde_json::to_value(result).unwrap())
    }

    fn params(tool: &str, arguments: Value) -> CallToolRequestParams {
        CallToolRequestParams::new(tool.to_owned())
            .with_arguments(serde_json::from_value(arguments).unwrap())
    }

    /// The `requestState` of the first round of a call to `tool`.
    async fn first_state(mcp: &FastMCP, tool: &str, arguments: Value) -> String {
        let client = connect(mcp).await;
        let first = call(&client, params(tool, arguments)).await.unwrap();
        client.close().await.unwrap();
        first["requestState"].as_str().unwrap().to_owned()
    }

    /// A retry of a call to `tool` that answers `confirm` with `answer`.
    fn retry(tool: &str, arguments: Value, state: &str, answer: Value) -> CallToolRequestParams {
        let mut params = params(tool, arguments);
        params.input_responses = Some(InputResponses::from([("confirm".to_owned(), answer)]));
        params.request_state = Some(state.to_owned());
        params
    }

    fn accepted() -> Value {
        json!({ "action": "accept", "content": { "confirmed": true } })
    }

    fn is_invalid_state(error: &ServiceError) -> bool {
        matches!(error, ServiceError::McpError(e) if e.code == ErrorCode::INVALID_PARAMS && e.message == INVALID_STATE)
    }

    #[rstest]
    #[case::accept(ElicitationAction::Accept, "confirmed: true")]
    #[case::decline(ElicitationAction::Decline, "declined")]
    #[case::cancel(ElicitationAction::Cancel, "cancelled")]
    #[tokio::test]
    async fn the_tool_receives_the_clients_answer(
        #[case] action: ElicitationAction,
        #[case] text: &str,
    ) {
        let client = answering(action).connect(&server("s")).await.unwrap();

        let result = client.call_tool("ask", json!({})).await.unwrap();

        assert_eq!(result.text(), Some(text));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_client_without_an_elicitation_handler_is_not_asked() {
        let client = Client::connect(&server("s")).await.unwrap();

        let error = client.call_tool("ask", json!({})).await.unwrap_err();

        assert_eq!(
            error.to_string(),
            "the client did not declare the elicitation capability, so the tool cannot ask it for input"
        );
        client.close().await.unwrap();
    }

    #[test]
    fn an_input_required_error_says_so() {
        let error = ToolError::input_required(InputRequired::default());

        assert_eq!(
            error.to_string(),
            "the tool is waiting on input from the client"
        );
    }

    #[rstest]
    #[case::the_same_call("s", "ask", json!({ "a": 1 }), true)]
    #[case::another_tool("s", "other", json!({ "a": 1 }), false)]
    #[case::other_arguments("s", "ask", json!({ "a": 2 }), false)]
    #[case::another_server("t", "ask", json!({ "a": 1 }), false)]
    #[tokio::test]
    async fn state_opens_only_for_the_call_it_was_sealed_for(
        #[case] server_name: &str,
        #[case] tool: &str,
        #[case] arguments: Value,
        #[case] opens: bool,
    ) {
        let state = first_state(&server("s"), "ask", json!({ "a": 1 })).await;
        let client = connect(&server(server_name)).await;

        let result = call(&client, retry(tool, arguments, &state, accepted())).await;

        assert_eq!(result.is_ok(), opens, "{result:?}");
        client.close().await.unwrap();
    }

    #[rstest]
    #[case::tampered(server("s"), "x")]
    #[case::expired(server("s").request_state_ttl(std::time::Duration::ZERO), "")]
    #[tokio::test]
    async fn state_that_does_not_open_is_invalid_params(
        #[case] mcp: FastMCP,
        #[case] suffix: &str,
    ) {
        let state = first_state(&mcp, "ask", json!({})).await + suffix;
        let client = connect(&mcp).await;

        let error = call(&client, retry("ask", json!({}), &state, accepted()))
            .await
            .unwrap_err();

        assert!(is_invalid_state(&error), "{error:?}");
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_response_the_server_did_not_ask_for_is_ignored() {
        let mcp = server("s");
        let client = connect(&mcp).await;
        let mut unsolicited = params("ask", json!({}));
        unsolicited.input_responses =
            Some(InputResponses::from([("confirm".to_owned(), accepted())]));

        let result = call(&client, unsolicited).await.unwrap();

        assert_eq!(result["resultType"], "input_required");
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn an_answer_that_is_not_an_elicitation_result_is_a_tool_error() {
        let mcp = server("s");
        let state = first_state(&mcp, "ask", json!({})).await;
        let client = connect(&mcp).await;

        let answer = json!({ "action": "shrug" });
        let result = call(&client, retry("ask", json!({}), &state, answer))
            .await
            .unwrap();

        assert_eq!(
            (
                result["isError"].clone(),
                result["content"][0]["text"]
                    .as_str()
                    .unwrap()
                    .starts_with("the client's answer does not match the form: ")
            ),
            (json!(true), true)
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn elicitation_outside_a_tool_is_an_error() {
        let raw = Raw::new(|ctx| async move {
            ctx.elicit::<Confirm>("confirm", "Sure?")
                .unwrap_err()
                .to_string()
        });
        let client = Client::connect(raw).await.unwrap();

        let result = client.call_tool("t", json!({})).await.unwrap();

        assert_eq!(
            result.text(),
            Some("elicitation is only available in tools")
        );
        client.close().await.unwrap();
    }
}
