//! Asking the client for input in the middle of a tool call.
//!
//! MCP 2026-07-28 has no session, so a tool cannot wait for an answer.
//! Instead [`Context::elicit`] ends the round with an input-required result,
//! the client answers and calls the tool again, and the handler runs from
//! the top.  On that run `elicit` returns the answer.  What the handler
//! stores with [`Context::set_request_state`] comes back on the next run
//! through [`Context::request_state`].

mod elicit;
mod form;
#[cfg(test)]
pub(crate) mod raw;
pub(crate) mod state;

use std::sync::{MutexGuard, PoisonError};

use serde_json::{Value, json};

pub use self::{elicit::Elicitation, state::RequestStateKeyError};
use crate::{
    Context, ProtocolError,
    middleware::RequestError,
    protocol,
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
///
/// A request that needs a client capability the client did not declare,
/// such as elicitation or sampling, fails the call with JSON-RPC error
/// -32021 instead, whose data names the capability.
#[derive(Debug, Default)]
pub struct InputRequired {
    requests: protocol::InputRequests,
}

impl InputRequired {
    /// Asks the client for each request, under its key.  The client answers
    /// and calls again, and the handler runs from the top.
    ///
    /// [`Context::elicit`] builds an elicitation request and reads its
    /// answer; this constructor is for requests it does not build, such as
    /// a sampling request.  [`Context::client_capabilities`] says which
    /// requests the client can answer.
    pub fn new(requests: impl IntoIterator<Item = (String, protocol::InputRequest)>) -> Self {
        Self {
            requests: requests.into_iter().collect(),
        }
    }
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
/// `InputRequiredResult` with a sealed `requestState`.  The handler's
/// failure stays an error, for the middleware to see.
pub(crate) async fn drive<F, Fut>(
    ctx: &Context,
    call: F,
) -> Result<protocol::CallToolResponse, RequestError>
where
    F: Fn(Context) -> Fut + Send + Sync,
    Fut: Future<Output = Result<ToolResult, ToolError>> + Send,
{
    *round(ctx) = begin(ctx)?;
    match complete(call(ctx.clone()).await) {
        Ok(response) => response,
        Err(request) => Ok(declared(ctx, &request)
            .map(|()| input_required(ctx, request))?
            .into()),
    }
}

/// An error when any of `request`'s requests needs a client capability that
/// the client did not declare, because the protocol forbids sending a
/// client a request it cannot answer.  The requests are in key order, so the
/// error names the same capability every time.
fn declared(ctx: &Context, request: &InputRequired) -> Result<(), ProtocolError> {
    let capabilities = ctx.client_capabilities();
    let mut needs = request.requests.values();
    let missing = needs.find_map(|request| missing(&capabilities, request));
    missing.map_or(Ok(()), |(name, required)| {
        missing_capability(name, &required)
    })
}

/// The capability `request` needs, when `capabilities` does not declare it:
/// its name for the error message, and the `requiredCapabilities` that the
/// error reports.
fn missing(
    capabilities: &protocol::ClientCapabilities,
    request: &protocol::InputRequest,
) -> Option<(&'static str, Value)> {
    match request {
        protocol::InputRequest::CreateMessage(_) => {
            let declared = capabilities.sampling.is_some();
            (!declared).then_some(("sampling", json!({ "sampling": {} })))
        }
        protocol::InputRequest::ListRoots(_) => {
            let declared = capabilities.roots.is_some();
            (!declared).then_some(("roots", json!({ "roots": {} })))
        }
        _ => missing_mode(capabilities.elicitation.as_ref(), request),
    }
}

/// The elicitation mode that `request` asks in, when the client did not
/// declare it.  A client that declares `elicitation` with neither `form`
/// nor `url` supports form mode only, as the spec treats an empty
/// `elicitation` object as form mode.
fn missing_mode(
    declared: Option<&protocol::ElicitationCapability>,
    request: &protocol::InputRequest,
) -> Option<(&'static str, Value)> {
    let url = matches!(
        request,
        protocol::InputRequest::Elicitation(elicit)
            if matches!(elicit.params, protocol::ElicitRequestParams::UrlElicitationParams { .. })
    );
    let (supported, name, mode) = match (url, declared) {
        (true, declared) => {
            let supported = declared.is_some_and(|declared| declared.url.is_some());
            (supported, "elicitation.url", json!({ "url": {} }))
        }
        (false, None) => (false, "elicitation", json!({})),
        (false, Some(declared)) => {
            let supported = declared.form.is_some() || declared.url.is_none();
            (supported, "elicitation.form", json!({ "form": {} }))
        }
    };
    (!supported).then_some((name, json!({ "elicitation": mode })))
}

/// The protocol's missing-capability error (-32021) for a client capability,
/// which `name` says in words and `required` gives as the
/// `requiredCapabilities` data.
fn missing_capability(name: &str, required: &Value) -> Result<(), ProtocolError> {
    let message = format!(
        "the request needs the client's {name} capability, which the client did not declare"
    );
    let data = json!({ "requiredCapabilities": required });
    let code = rmcp::model::ErrorCode::MISSING_REQUIRED_CLIENT_CAPABILITY;
    Err(rmcp::ErrorData::new(code, message, Some(data)).into())
}

/// The round a request starts: this request's responses, and the answers
/// and state from its sealed `requestState`.
///
/// A response is read whether or not the server asked for it, as SEP-2322
/// says a server should ignore what it does not recognize: a handler reads
/// only the keys it asks for, and a client that answers before it is asked
/// could as well answer when asked.  An answer sealed in an earlier round
/// wins over a response under the same key, so a retry cannot change an
/// answer the handler already acted on.
fn begin(ctx: &Context) -> Result<Round, ProtocolError> {
    let mut answers = ctx.raw_input_responses().cloned().unwrap_or_default();
    well_formed(&answers)?;
    let Some(sealed) = ctx.raw_request_state() else {
        return Ok(Round {
            answers,
            state: None,
        });
    };
    let opened = ctx.codec().open(sealed, &binding(ctx), state::now());
    let envelope = opened.ok_or_else(invalid_state)?;
    answers.extend(envelope.answers);
    Ok(Round {
        answers,
        state: envelope.state,
    })
}

/// An error when a response is not an object, as every kind of answer the
/// protocol allows is: an elicitation, sampling, or roots result.
fn well_formed(responses: &protocol::InputResponses) -> Result<(), ProtocolError> {
    let malformed = responses.iter().find(|(_, value)| !value.is_object());
    malformed.map_or(Ok(()), |(key, _)| {
        let message = format!("the input response {key} is not an object");
        Err(ProtocolError::invalid_params(message))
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
#[expect(
    deprecated,
    reason = "2026-07-28 deprecates sampling, which the capability tests ask for"
)]
mod tests {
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
