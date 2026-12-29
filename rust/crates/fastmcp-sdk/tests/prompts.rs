//! Prompts defined with `#[prompt]` and called through the client.

#![expect(
    clippy::unwrap_used,
    clippy::panic,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    Context, FastMCP, Json, ProtocolError, State,
    client::{Client, ClientError},
    prompt, prompts,
    prompts::{Arguments, Message, Prompt, PromptError, PromptResult},
};
use rstest::rstest;
use serde_json::{Value, json};

/// Ask for a code review.
#[prompt]
fn review_code(
    /// The code to review.
    code: String,
    language: Option<String>,
) -> Vec<Message> {
    let language = language.unwrap_or_else(|| "text".to_owned());
    vec![Message::user(
        [format!("Review this {language} code:\n"), code].concat(),
    )]
}

#[derive(Clone)]
struct Greeting(&'static str);

/// Greet someone a number of times.
#[prompt(name = "greet", title = "Greeting", tags = ["social"])]
fn greeting(
    ctx: &Context,
    State(Greeting(word)): State<Greeting>,
    name: String,
    times: u8,
    excited: bool,
) -> Result<PromptResult, PromptError> {
    if times == 0 {
        return Err(PromptError::protocol(ProtocolError::invalid_params(
            "times must be at least 1",
        )));
    }
    let mark = if excited { "!" } else { "." };
    let line = name + mark;
    let text = vec![format!("{word}, {line}"); usize::from(times)].join(" ");
    Ok(PromptResult::new([Message::assistant(text)])
        .description(format!("for {}", ctx.request_id())))
}

#[prompt]
fn total(values: Json<Vec<i64>>) -> String {
    values.0.into_iter().sum::<i64>().to_string()
}

fn server() -> FastMCP {
    FastMCP::new("Prompts")
        .state(Greeting("Hello"))
        .prompts(prompts![review_code, greeting, total])
}

async fn get(name: &str, arguments: Value) -> Result<Value, ClientError> {
    let client = Client::connect(&server()).await.unwrap();
    let result = client.get_prompt(name, arguments).await;
    client.close().await.unwrap();
    Ok(serde_json::to_value(result?).unwrap())
}

#[tokio::test]
async fn prompts_list_their_arguments_from_the_signature() {
    let client = Client::connect(&server()).await.unwrap();

    let prompts = client.list_prompts().await.unwrap();

    insta::assert_json_snapshot!(prompts, @r#"
    [
      {
        "name": "greet",
        "title": "Greeting",
        "description": "Greet someone a number of times.",
        "arguments": [
          {
            "name": "name",
            "required": true
          },
          {
            "name": "times",
            "description": "Provide a value matching the following JSON schema: {\"format\":\"uint8\",\"maximum\":255,\"minimum\":0,\"type\":\"integer\"}. Encode non-string values as JSON.",
            "required": true
          },
          {
            "name": "excited",
            "description": "Provide a value matching the following JSON schema: {\"type\":\"boolean\"}. Encode non-string values as JSON.",
            "required": true
          }
        ],
        "_meta": {
          "fastmcp": {
            "tags": [
              "social"
            ]
          }
        }
      },
      {
        "name": "review_code",
        "description": "Ask for a code review.",
        "arguments": [
          {
            "name": "code",
            "description": "The code to review.",
            "required": true
          },
          {
            "name": "language",
            "required": false
          }
        ],
        "_meta": {
          "fastmcp": {
            "tags": []
          }
        }
      },
      {
        "name": "total",
        "arguments": [
          {
            "name": "values",
            "description": "Provide a value matching the following JSON schema: {\"items\":{\"format\":\"int64\",\"type\":\"integer\"},\"type\":\"array\"}. Encode non-string values as JSON.",
            "required": true
          }
        ],
        "_meta": {
          "fastmcp": {
            "tags": []
          }
        }
      }
    ]
    "#);
    client.close().await.unwrap();
}

#[rstest]
#[case::optional_missing("review_code", json!({ "code": "x = 1" }), "Review this text code:\nx = 1")]
#[case::optional_present("review_code", json!({ "code": "x = 1", "language": "python" }), "Review this python code:\nx = 1")]
#[case::parsed("greet", json!({ "name": "Ada", "times": "2", "excited": "true" }), "Hello, Ada! Hello, Ada!")]
#[case::json("total", json!({ "values": "[1, 2, 3]" }), "6")]
#[tokio::test]
async fn arguments_are_read_by_type(
    #[case] name: &str,
    #[case] arguments: Value,
    #[case] text: &str,
) {
    let result = get(name, arguments).await.unwrap();

    assert_eq!(result["messages"][0]["content"]["text"], json!(text));
}

#[tokio::test]
async fn a_prompt_reads_the_context_and_state() {
    let arguments = json!({ "name": "Ada", "times": "1", "excited": "false" });

    let result = get("greet", arguments).await.unwrap();

    assert_eq!(
        (
            &result["messages"][0]["content"]["text"],
            &result["description"]
        ),
        (&json!("Hello, Ada."), &json!("for 1"))
    );
}

#[rstest]
#[case::missing("review_code", json!({}), r#"invalid arguments: "code" is required (-32602)"#)]
#[case::unreadable("greet", json!({ "name": "Ada", "times": "many", "excited": "no" }), r#"invalid arguments: "times" must be an integer from 0 to 255, not "many" (-32602)"#)]
#[case::returned("greet", json!({ "name": "Ada", "times": "0", "excited": "true" }), "times must be at least 1 (-32602)")]
#[tokio::test]
async fn bad_arguments_are_protocol_errors(
    #[case] name: &str,
    #[case] arguments: Value,
    #[case] message: &str,
) {
    let error = get(name, arguments).await.unwrap_err();

    assert_eq!(error.to_string(), message);
}

fn boom() -> Message {
    panic!("the handler panicked")
}

fn gone() -> Result<String, PromptError> {
    Err(ProtocolError::invalid_params("no such topic"))?;
    Ok(String::new())
}

#[rstest]
#[case::panic_in_the_future(
    Prompt::new("p", |_: Context, _: Arguments| async { boom() }),
    "Error rendering prompt 'p' (-32603)"
)]
#[case::panic_before_the_future(
    Prompt::new("p", |_: Context, _: Arguments| std::future::ready(boom())),
    "Error rendering prompt 'p' (-32603)"
)]
#[case::protocol_error_by_question_mark(
    Prompt::new("p", |_: Context, _: Arguments| async { gone() }),
    "no such topic (-32602)"
)]
#[tokio::test]
async fn failures_reach_the_client_when_details_are_masked(
    #[case] prompt: Prompt,
    #[case] message: &str,
) {
    let mcp = FastMCP::new("s").mask_error_details(true).prompt(prompt);
    let client = Client::connect(&mcp).await.unwrap();

    let error = client.get_prompt("p", json!({})).await.unwrap_err();

    assert_eq!(error.to_string(), message);
    client.close().await.unwrap();
}

#[test]
fn a_prompt_function_stays_callable() {
    assert_eq!(
        review_code("x".to_owned(), None),
        vec![Message::user("Review this text code:\nx")]
    );
}
