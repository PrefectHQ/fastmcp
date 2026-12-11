//! Tools that ask the client for input, called through the in-memory
//! client, which answers and retries.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    Context, Error, FastMCP,
    client::{Client, ClientBuilder, ClientError},
    elicitation::{Elicitation, InputRequired},
    protocol::{ElicitResult, ElicitationAction},
    tools::{Tool, ToolError},
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

#[derive(Deserialize, JsonSchema, PartialEq)]
struct Name {
    name: String,
}

#[derive(Deserialize, JsonSchema, PartialEq)]
struct Age {
    age: u32,
}

/// A tool that asks to confirm, and says what the client answered.
fn delete() -> Tool {
    Tool::new("delete", |ctx: Context, _: Empty| async move {
        Ok::<_, ToolError>(match ctx.elicit::<Confirm>("confirm", "Delete?")? {
            Elicitation::Accept(Confirm { confirmed }) => format!("confirmed: {confirmed}"),
            Elicitation::Decline | Elicitation::Cancel => "not confirmed".to_owned(),
        })
    })
}

/// A client that answers every question with `action` and `content`.
fn answering(action: ElicitationAction, content: Option<Value>) -> ClientBuilder {
    Client::builder().on_elicitation(move |_| {
        let mut result = ElicitResult::new(action.clone());
        result.content.clone_from(&content);
        async move { result }
    })
}

/// Calls the tool named `delete` on `mcp` from a client built by `builder`,
/// and returns the text of the result.
async fn call(mcp: FastMCP, builder: ClientBuilder) -> Result<String, ClientError> {
    let client = builder.connect(&mcp).await.unwrap();
    let result = client.call_tool("delete", json!({})).await;
    client.close().await.unwrap();
    Ok(result?.text().unwrap().to_owned())
}

#[tokio::test]
async fn an_input_required_round_is_not_masked() {
    let mcp = FastMCP::new("s").mask_error_details(true).tool(delete());
    let builder = answering(
        ElicitationAction::Accept,
        Some(json!({ "confirmed": false })),
    );

    let answer = call(mcp, builder).await.unwrap();

    assert_eq!(answer, "confirmed: false");
}

#[tokio::test]
async fn an_answer_that_breaks_the_form_is_a_tool_error() {
    let mcp = FastMCP::new("s").tool(delete());
    let builder = answering(
        ElicitationAction::Accept,
        Some(json!({ "confirmed": "yes" })),
    );

    let error = call(mcp, builder).await.unwrap_err();

    assert!(
        error.to_string().starts_with(
            "the client's answer breaks the form: the field `confirmed` is not a boolean"
        ),
        "{error}"
    );
}

#[derive(Deserialize, JsonSchema)]
#[serde(deny_unknown_fields)]
struct Strict {
    #[expect(dead_code, reason = "only deserialized")]
    confirmed: bool,
}

#[tokio::test]
async fn an_answer_the_type_refuses_is_a_tool_error() {
    let strict = Tool::new("delete", |ctx: Context, _: Empty| async move {
        ctx.elicit::<Strict>("confirm", "Delete?")?;
        Ok::<_, ToolError>("asked")
    });
    let mcp = FastMCP::new("s").tool(strict);
    let builder = answering(
        ElicitationAction::Accept,
        Some(json!({ "confirmed": true, "extra": 1 })),
    );

    let error = call(mcp, builder).await.unwrap_err();

    assert!(
        error
            .to_string()
            .starts_with("the client's answer does not match the form: unknown field `extra`"),
        "{error}"
    );
}

#[tokio::test]
async fn a_tool_asks_one_question_after_another() {
    let profile = Tool::new("delete", |ctx: Context, _: Empty| async move {
        let name = ctx.elicit::<Name>("name", "name")?;
        let age = ctx.elicit::<Age>("age", "age")?;
        let ferris = Name {
            name: "Ferris".to_owned(),
        };
        Ok::<_, ToolError>(format!(
            "{} {}",
            name == Elicitation::Accept(ferris),
            age == Elicitation::Accept(Age { age: 9 })
        ))
    });
    let answers = json!({ "name": { "name": "Ferris" }, "age": { "age": 9 } });
    let builder = Client::builder().on_elicitation(move |request| {
        let message = serde_json::to_value(&request).unwrap()["message"].clone();
        let content = answers[message.as_str().unwrap()].clone();
        async move { ElicitResult::new(ElicitationAction::Accept).with_content(content) }
    });

    let answer = call(FastMCP::new("s").tool(profile), builder)
        .await
        .unwrap();

    assert_eq!(answer, "true true");
}

#[derive(Deserialize, JsonSchema, Debug)]
#[serde(rename_all = "lowercase")]
enum Shelf {
    Top,
    Bottom,
}

#[derive(Deserialize, JsonSchema)]
struct Placement {
    shelf: Shelf,
}

#[tokio::test]
async fn a_form_field_can_be_an_enum() {
    let place = Tool::new("delete", |ctx: Context, _: Empty| async move {
        let placement = ctx.elicit::<Placement>("shelf", "Which shelf?")?;
        Ok::<_, ToolError>(match placement {
            Elicitation::Accept(Placement { shelf }) => format!("{shelf:?}"),
            Elicitation::Decline | Elicitation::Cancel => String::new(),
        })
    });
    let builder = answering(
        ElicitationAction::Accept,
        Some(json!({ "shelf": "bottom" })),
    );

    let answer = call(FastMCP::new("s").tool(place), builder).await.unwrap();

    assert_eq!(answer, "Bottom");
}

#[tokio::test]
async fn request_state_carries_over_to_the_next_round() {
    let count = Tool::new("delete", |ctx: Context, _: Empty| async move {
        let rounds = ctx.request_state::<u32>().unwrap_or(0) + 1;
        ctx.set_request_state(&rounds)?;
        ctx.elicit::<Confirm>("confirm", "Delete?")?;
        Ok::<_, ToolError>(rounds)
    });
    let builder = answering(ElicitationAction::Decline, None);

    let answer = call(FastMCP::new("s").tool(count), builder).await.unwrap();

    assert_eq!(answer, "2");
}

#[tokio::test]
async fn a_round_with_no_requests_carries_only_the_state() {
    let retry = Tool::new("delete", |ctx: Context, _: Empty| async move {
        let Some(state) = ctx.request_state::<String>() else {
            ctx.set_request_state(&"saved")?;
            return Err(ToolError::input_required(InputRequired::default()));
        };
        Ok(state)
    });

    let answer = call(FastMCP::new("s").tool(retry), Client::builder()).await;

    assert_eq!(answer.unwrap(), "saved");
}

#[tokio::test]
async fn a_tool_that_asks_every_round_stops_at_the_clients_cap() {
    let endless = Tool::new("delete", |ctx: Context, _: Empty| async move {
        let round = ctx.request_state::<u32>().unwrap_or(0);
        ctx.set_request_state(&(round + 1))?;
        ctx.elicit::<Confirm>(&format!("confirm {round}"), "Delete?")?;
        Ok::<_, ToolError>(())
    });
    let builder = answering(ElicitationAction::Decline, None);

    let error = call(FastMCP::new("s").tool(endless), builder)
        .await
        .unwrap_err();

    assert_eq!(
        error.to_string(),
        "the connection failed: input_required did not complete within 10 MRTR rounds"
    );
}

#[tokio::test]
async fn a_request_state_key_shorter_than_32_bytes_is_refused() {
    let mcp = FastMCP::new("s").request_state_key("short");

    let error = mcp
        .serve_io(tokio::io::empty(), tokio::io::sink())
        .await
        .unwrap_err();

    assert!(matches!(error, Error::RequestStateKey(_)), "{error}");
}
