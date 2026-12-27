//! A prompt's or a resource's sealed state opens only for the request that
//! it was sealed for.

use rmcp::{
    model::{
        ClientRequest, ElicitResult, ErrorCode, GetPromptRequest, GetPromptRequestParams,
        ReadResourceRequest, ReadResourceRequestParams,
    },
    service::ServiceError,
};
use serde::Deserialize;
use serde_json::{Value, json};

use super::{Elicitation, INVALID_STATE, InputRequired};
use crate::{
    Context, FastMCP,
    client::Client,
    prompts::{Arguments, Prompt, PromptError},
    protocol::{ElicitationAction, InputResponses},
    resources::{Params, Resource, ResourceError},
};

#[derive(Deserialize, schemars::JsonSchema)]
struct Confirm {
    #[expect(dead_code, reason = "only deserialized")]
    confirmed: bool,
}

fn prompt(name: &str) -> Prompt {
    Prompt::new(name, |ctx: Context, _: Arguments| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, PromptError>(format!("{}", matches!(answer, Elicitation::Accept(_))))
    })
}

fn resource(uri: &str) -> Resource {
    Resource::new(uri, |ctx: Context, _: Params| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, ResourceError>(format!("{}", matches!(answer, Elicitation::Accept(_))))
    })
    .unwrap()
}

fn server() -> FastMCP {
    FastMCP::new("s")
        .request_state_key("a-request-state-key-of-32-bytes!")
        .prompt(prompt("one"))
        .prompt(prompt("two"))
        .resource(resource("note://one"))
        .resource(resource("note://two"))
}

fn client_builder() -> crate::client::ClientBuilder {
    Client::builder().on_elicitation(|_| async { ElicitResult::new(ElicitationAction::Decline) })
}

fn answers() -> InputResponses {
    let answer = json!({ "action": "accept", "content": { "confirmed": true } });
    InputResponses::from([("confirm".to_owned(), answer)])
}

async fn get_prompt(
    client: &Client,
    name: &str,
    state: Option<&str>,
) -> Result<Value, ServiceError> {
    get_prompt_answered(client, name, state, answers()).await
}

async fn get_prompt_answered(
    client: &Client,
    name: &str,
    state: Option<&str>,
    responses: InputResponses,
) -> Result<Value, ServiceError> {
    let mut params = GetPromptRequestParams::new(name);
    params.request_state = state.map(str::to_owned);
    params.input_responses = state.map(|_| responses);
    let request = ClientRequest::GetPromptRequest(GetPromptRequest::new(params));
    let result = client
        .connection()
        .service()
        .peer()
        .send_request(request)
        .await?;
    Ok(serde_json::to_value(result).unwrap())
}

async fn read_resource(
    client: &Client,
    uri: &str,
    state: Option<&str>,
) -> Result<Value, ServiceError> {
    read_resource_answered(client, uri, state, answers()).await
}

async fn read_resource_answered(
    client: &Client,
    uri: &str,
    state: Option<&str>,
    responses: InputResponses,
) -> Result<Value, ServiceError> {
    let mut params = ReadResourceRequestParams::new(uri);
    params.request_state = state.map(str::to_owned);
    params.input_responses = state.map(|_| responses);
    let request = ClientRequest::ReadResourceRequest(ReadResourceRequest::new(params));
    let result = client
        .connection()
        .service()
        .peer()
        .send_request(request)
        .await?;
    Ok(serde_json::to_value(result).unwrap())
}

fn is_invalid_state(error: &ServiceError) -> bool {
    matches!(error, ServiceError::McpError(e) if e.code == ErrorCode::INVALID_PARAMS && e.message == INVALID_STATE)
}

#[tokio::test]
async fn a_prompts_state_opens_for_that_prompt_only() {
    let client = client_builder().connect(&server()).await.unwrap();
    let first = get_prompt(&client, "one", None).await.unwrap();
    let state = first["requestState"].as_str().unwrap();

    let same = get_prompt(&client, "one", Some(state)).await.unwrap();
    let other = get_prompt(&client, "two", Some(state)).await.unwrap_err();
    let resource = read_resource(&client, "note://one", Some(state))
        .await
        .unwrap_err();

    assert_eq!(
        (
            first["resultType"].clone(),
            same["messages"][0]["content"]["text"].clone(),
            is_invalid_state(&other),
            is_invalid_state(&resource),
        ),
        (json!("input_required"), json!("true"), true, true)
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_resources_state_opens_for_that_resource_only() {
    let client = client_builder().connect(&server()).await.unwrap();
    let first = read_resource(&client, "note://one", None).await.unwrap();
    let state = first["requestState"].as_str().unwrap();

    let same = read_resource(&client, "note://one", Some(state))
        .await
        .unwrap();
    let other = read_resource(&client, "note://two", Some(state))
        .await
        .unwrap_err();
    let prompt = get_prompt(&client, "one", Some(state)).await.unwrap_err();

    assert_eq!(
        (
            first["resultType"].clone(),
            same["contents"][0]["text"].clone(),
            is_invalid_state(&other),
            is_invalid_state(&prompt),
        ),
        (json!("input_required"), json!("true"), true, true)
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_prompt_or_resource_can_end_a_round_with_only_its_state() {
    let waiting = Prompt::new("wait", |_: Context, _: Arguments| async {
        Err::<String, _>(PromptError::input_required(InputRequired::default()))
    });
    let reading = Resource::new("note://wait", |_: Context, _: Params| async {
        Err::<String, _>(ResourceError::input_required(InputRequired::default()))
    })
    .unwrap();
    let mcp = FastMCP::new("s").prompt(waiting).resource(reading);
    let client = client_builder().connect(&mcp).await.unwrap();

    let prompt = get_prompt(&client, "wait", None).await.unwrap();
    let resource = read_resource(&client, "note://wait", None).await.unwrap();

    assert_eq!(
        (
            prompt["resultType"].clone(),
            prompt.get("inputRequests").cloned(),
            resource["resultType"].clone(),
            resource.get("inputRequests").cloned(),
        ),
        (json!("input_required"), None, json!("input_required"), None)
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_client_answers_a_prompt_that_asks() {
    let client = client_builder().connect(&server()).await.unwrap();

    let result = client.get_prompt("one", json!({})).await.unwrap();

    assert_eq!(
        json!(result.messages[0].content),
        json!({ "type": "text", "text": "false" })
    );
    client.close().await.unwrap();
}

fn wrong_answer() -> InputResponses {
    let answer = json!({ "action": "accept", "content": { "confirmed": "yes" } });
    InputResponses::from([("confirm".to_owned(), answer)])
}

#[tokio::test]
async fn a_bad_answer_to_a_prompt_or_resource_is_invalid_params() {
    let client = client_builder().connect(&server()).await.unwrap();
    let prompt = get_prompt(&client, "one", None).await.unwrap();
    let resource = read_resource(&client, "note://one", None).await.unwrap();
    let prompt_state = prompt["requestState"].as_str().unwrap();
    let resource_state = resource["requestState"].as_str().unwrap();

    let prompt = get_prompt_answered(&client, "one", Some(prompt_state), wrong_answer())
        .await
        .unwrap_err();
    let resource =
        read_resource_answered(&client, "note://one", Some(resource_state), wrong_answer())
            .await
            .unwrap_err();

    let message = "the client's answer breaks the form: the field `confirmed` is not a boolean";
    assert_eq!(
        (prompt.to_string(), resource.to_string()),
        (
            format!("Mcp error: -32602: {message}"),
            format!("Mcp error: -32602: {message}")
        )
    );
    client.close().await.unwrap();
}
