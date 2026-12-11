//! Tests for the input-required rounds.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates sampling, which the capability tests ask for"
)]

use rmcp::{
    model::{
        CallToolRequest, CallToolRequestParams, ClientRequest, CreateMessageRequest,
        CreateMessageRequestParams, ElicitRequest, ElicitRequestParams, ElicitResult,
        ElicitationSchema, ErrorCode, InputRequest, ListRootsRequest, SamplingMessage,
    },
    service::ServiceError,
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

use super::{Elicitation, INVALID_STATE, InputRequired, missing, raw::Raw};
use crate::{
    Context, FastMCP,
    client::{Client, ClientBuilder},
    protocol::{self, ElicitationAction, InputResponses},
    tools::{Tool, ToolError},
};

const KEY: &str = "a-request-state-key-of-32-bytes!";

#[derive(Debug, Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

/// The arguments of the tools these tests call, which bind the sealed
/// state to the call.
#[derive(Deserialize, JsonSchema)]
struct Args {
    #[expect(dead_code, reason = "only deserialized")]
    a: Option<i64>,
}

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
        let result = ElicitResult::new(action.clone()).with_content(json!({ "confirmed": true }));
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

/// A tool that asks the client for `request` under the key `"input"`.
fn asking(request: InputRequest) -> Tool {
    Tool::new("ask", move |_: Context, _: Args| {
        let request = request.clone();
        async move {
            Err::<(), _>(ToolError::input_required(InputRequired::new([(
                "input".to_owned(),
                request,
            )])))
        }
    })
}

fn sampling() -> InputRequest {
    let params = CreateMessageRequestParams::new(vec![SamplingMessage::user_text("hi")], 50);
    InputRequest::CreateMessage(CreateMessageRequest::new(params))
}

fn elicitation() -> InputRequest {
    let schema = ElicitationSchema::from_type::<Confirm>().unwrap();
    let params = ElicitRequestParams::FormElicitationParams {
        meta: None,
        message: "Sure?".to_owned(),
        requested_schema: schema,
    };
    InputRequest::Elicitation(ElicitRequest::new(params))
}

fn url_elicitation() -> InputRequest {
    let params = ElicitRequestParams::UrlElicitationParams {
        meta: None,
        message: "Sign in".to_owned(),
        url: "https://example.com/connect".to_owned(),
        elicitation_id: String::new(),
    };
    InputRequest::Elicitation(ElicitRequest::new(params))
}

/// Client capabilities whose `elicitation` is `declared`, as JSON.
fn declaring(declared: &Value) -> protocol::ClientCapabilities {
    serde_json::from_value(json!({ "elicitation": declared })).unwrap()
}

#[rstest]
#[case::form_with_an_empty_object(elicitation(), json!({}), None)]
#[case::form_with_form(elicitation(), json!({ "form": {} }), None)]
#[case::form_with_both(elicitation(), json!({ "form": {}, "url": {} }), None)]
#[case::form_with_url_only(
    elicitation(),
    json!({ "url": {} }),
    Some(("elicitation.form", json!({ "form": {} })))
)]
#[case::url_with_url(url_elicitation(), json!({ "url": {} }), None)]
#[case::url_with_both(url_elicitation(), json!({ "form": {}, "url": {} }), None)]
#[case::url_with_an_empty_object(
    url_elicitation(),
    json!({}),
    Some(("elicitation.url", json!({ "url": {} })))
)]
#[case::url_with_form_only(
    url_elicitation(),
    json!({ "form": {} }),
    Some(("elicitation.url", json!({ "url": {} })))
)]
fn an_elicitation_needs_the_mode_the_client_declared(
    #[case] request: InputRequest,
    #[case] declared: Value,
    #[case] expected: Option<(&str, Value)>,
) {
    let expected = expected.map(|(name, needed)| (name, json!({ "elicitation": needed })));

    assert_eq!(missing(&declaring(&declared), &request), expected);
}

#[tokio::test]
async fn a_url_request_to_a_form_only_client_is_missing_the_url_mode() {
    let error = refusal(asking(url_elicitation())).await;

    let data = json!({ "requiredCapabilities": { "elicitation": { "url": {} } } });
    assert!(
        matches!(&error, ServiceError::McpError(e) if e.code == ErrorCode(-32021) && e.data == Some(data) && e.message.contains("elicitation.url")),
        "{error:?}"
    );
}

/// The error a client gets when it calls `tool`, which needs a
/// capability the client did not declare.
async fn refusal(tool: Tool) -> ServiceError {
    let client = Client::connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();
    let error = call(&client, params("ask", json!({}))).await.unwrap_err();
    client.close().await.unwrap();
    error
}

/// Whether `error` is the missing-capability error naming `capability`.
fn is_missing(error: &ServiceError, capability: &str) -> bool {
    let message = format!(
        "the request needs the client's {capability} capability, which the client did not declare"
    );
    let data = json!({ "requiredCapabilities": { capability: {} } });
    matches!(error, ServiceError::McpError(e) if e.code == ErrorCode(-32021) && e.data == Some(data) && e.message == message)
}

#[rstest]
#[case::elicitation(elicitation(), "elicitation")]
#[case::sampling(sampling(), "sampling")]
#[case::roots(InputRequest::ListRoots(ListRootsRequest::default()), "roots")]
#[tokio::test]
async fn a_request_for_input_the_client_cannot_give_is_missing_capability(
    #[case] request: InputRequest,
    #[case] capability: &str,
) {
    let error = refusal(asking(request)).await;

    assert!(is_missing(&error, capability), "{error:?}");
}

#[tokio::test]
async fn elicit_without_the_elicitation_capability_is_missing_capability() {
    let error = refusal(ask("ask")).await;

    assert!(is_missing(&error, "elicitation"), "{error:?}");
}

#[rstest]
#[case::declared(answering(ElicitationAction::Accept), true)]
#[case::not_declared(Client::builder(), false)]
#[tokio::test]
async fn a_handler_reads_the_capabilities_the_client_declared(
    #[case] builder: ClientBuilder,
    #[case] declared: bool,
) {
    let tool = Tool::new("caps", |ctx: Context, _: Args| async move {
        ctx.client_capabilities().elicitation.is_some()
    });
    let client = builder
        .connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();

    let result = client.call_tool("caps", json!({})).await.unwrap();

    assert_eq!(result.text(), Some(declared.to_string().as_str()));
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_input_required_result_names_the_server() {
    let client = connect(&server("s")).await;

    let first = call(&client, params("ask", json!({}))).await.unwrap();

    assert_eq!(
        first["_meta"]["io.modelcontextprotocol/serverInfo"]["name"],
        "s"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_client_with_a_form_handler_declares_form_mode_only() {
    let tool = Tool::new("caps", |ctx: Context, _: Args| async move {
        json!(ctx.client_capabilities().elicitation).to_string()
    });
    let client = answering(ElicitationAction::Accept)
        .connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();

    let result = client.call_tool("caps", json!({})).await.unwrap();

    assert_eq!(result.text(), Some(r#"{"form":{}}"#));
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
async fn state_that_does_not_open_is_invalid_params(#[case] mcp: FastMCP, #[case] suffix: &str) {
    let state = first_state(&mcp, "ask", json!({})).await + suffix;
    let client = connect(&mcp).await;

    let error = call(&client, retry("ask", json!({}), &state, accepted()))
        .await
        .unwrap_err();

    assert!(is_invalid_state(&error), "{error:?}");
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_answer_sent_before_the_server_asked_is_read() {
    let mcp = server("s");
    let client = connect(&mcp).await;
    let mut unsolicited = params("ask", json!({}));
    unsolicited.input_responses = Some(InputResponses::from([
        ("confirm".to_owned(), accepted()),
        ("unknown".to_owned(), json!({ "action": "accept" })),
    ]));

    let result = call(&client, unsolicited).await.unwrap();

    assert_eq!(result["content"][0]["text"], "confirmed: true");
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_answer_that_is_not_an_object_is_invalid_params() {
    let client = connect(&server("s")).await;
    let mut malformed = params("ask", json!({}));
    malformed.input_responses = Some(InputResponses::from([("confirm".to_owned(), json!(1))]));

    let error = call(&client, malformed).await.unwrap_err();

    assert!(
        matches!(&error, ServiceError::McpError(e) if e.code == ErrorCode::INVALID_PARAMS && e.message == "the input response confirm is not an object"),
        "{error:?}"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_answer_from_an_earlier_round_cannot_be_replaced() {
    let two = Tool::new("two", |ctx: Context, _: Args| async move {
        let first = ctx.elicit::<Confirm>("first", "First?")?;
        ctx.elicit::<Confirm>("second", "Second?")?;
        Ok::<_, ToolError>(format!("{first:?}"))
    });
    let mcp = FastMCP::new("s").request_state_key(KEY).tool(two);
    let client = connect(&mcp).await;
    let mut first = params("two", json!({}));
    first.input_responses = Some(InputResponses::from([(
        "first".to_owned(),
        json!({ "action": "decline" }),
    )]));
    let asked = call(&client, first).await.unwrap();
    let mut second = params("two", json!({}));
    second.request_state = Some(asked["requestState"].as_str().unwrap().to_owned());
    second.input_responses = Some(InputResponses::from([
        ("first".to_owned(), accepted()),
        ("second".to_owned(), accepted()),
    ]));

    let result = call(&client, second).await.unwrap();

    assert_eq!(result["content"][0]["text"], "Decline");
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
async fn elicitation_outside_a_tool_resource_or_prompt_is_an_error() {
    let raw = Raw::on("tools/list", |ctx| async move {
        ctx.elicit::<Confirm>("confirm", "Sure?")
            .unwrap_err()
            .to_string()
    });
    let client = Client::connect(raw).await.unwrap();

    let result = client.call_tool("t", json!({})).await.unwrap();

    assert_eq!(
        result.text(),
        Some("elicitation is only available in tools, resources, and prompts")
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_url_request_outside_a_tool_resource_or_prompt_is_an_error() {
    let raw = Raw::on("tools/list", |ctx| async move {
        ctx.elicit_url("go", "Open it", "https://example.com")
            .unwrap_err()
            .to_string()
    });
    let client = Client::connect(raw).await.unwrap();

    let result = client.call_tool("t", json!({})).await.unwrap();

    assert_eq!(
        result.text(),
        Some("elicitation is only available in tools, resources, and prompts")
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn state_that_cannot_be_serialized_is_an_error() {
    let raw = Raw::on("tools/list", |ctx| async move {
        let unkeyable = std::collections::HashMap::from([((1, 2), 3)]);
        ctx.set_request_state(&unkeyable).unwrap_err().to_string()
    });
    let client = Client::connect(raw).await.unwrap();

    let result = client.call_tool("t", json!({})).await.unwrap();

    assert_eq!(result.text(), Some("key must be a string"),);
    client.close().await.unwrap();
}

#[rstest]
#[case::accept(ElicitationAction::Accept, "Accept(true) Accept(())")]
#[case::decline(ElicitationAction::Decline, "Decline Decline")]
#[case::cancel(ElicitationAction::Cancel, "Cancel Cancel")]
#[tokio::test]
async fn a_handler_asks_for_a_value_and_a_url_in_one_round(
    #[case] action: ElicitationAction,
    #[case] answers: &str,
) {
    let tool = Tool::new("all", |ctx: Context, _: Args| async move {
        let none = Vec::<super::Choice>::new();
        let empty = (
            ctx.elicit_choice("one", "?", none.clone())
                .unwrap_err()
                .to_string(),
            ctx.elicit_choices("many", "?", none)
                .unwrap_err()
                .to_string(),
        );
        let flag = ctx.elicit_value::<bool>("flag", "?")?;
        let link = ctx.elicit_url("link", "Open it", "https://example.com")?;
        Ok::<_, ToolError>(format!("{empty:?} {flag:?} {link:?}"))
    });
    let mcp = FastMCP::new("s").request_state_key(KEY).tool(tool);
    let client = Client::builder()
        .on_elicitation({
            let action = action.clone();
            move |_| {
                let result =
                    ElicitResult::new(action.clone()).with_content(json!({ "value": true }));
                async move { result }
            }
        })
        .on_url_elicitation(move |_| {
            let result = ElicitResult::new(action.clone());
            async move { result }
        })
        .connect(&mcp)
        .await
        .unwrap();

    let result = client.call_tool("all", json!({})).await.unwrap();

    let none = "a choice question needs at least one choice";
    assert_eq!(
        result.text(),
        Some(format!("({none:?}, {none:?}) {answers}").as_str())
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_answer_the_handler_never_read_is_not_sealed_into_the_state() {
    let client = connect(&server("s")).await;
    let mut first = params("ask", json!({}));
    first.input_responses = Some(InputResponses::from([(
        "unasked".to_owned(),
        json!({ "action": "accept", "content": { "pad": "x".repeat(10_000) } }),
    )]));

    let result = call(&client, first).await.unwrap();

    assert!(result["requestState"].as_str().unwrap().len() < 1_000);
    client.close().await.unwrap();
}

#[tokio::test]
async fn answers_that_total_more_than_the_limit_are_refused() {
    let client = connect(&server("s")).await;
    let mut first = params("ask", json!({}));
    first.input_responses = Some(InputResponses::from([(
        "confirm".to_owned(),
        json!({ "action": "accept", "content": { "pad": "x".repeat(300_000) } }),
    )]));

    let error = call(&client, first).await.unwrap_err();

    assert!(
        matches!(&error, ServiceError::McpError(e) if e.code == ErrorCode::INVALID_PARAMS
            && e.message == "the inputResponses are larger than 262144 bytes"),
        "{error}"
    );
    client.close().await.unwrap();
}
