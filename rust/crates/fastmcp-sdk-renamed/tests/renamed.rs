//! The fastmcp macros in a package that renames the `fastmcp-sdk`
//! dependency to `fm`.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fm::{
    Context, FastMCP, State, client::Client, prompt, prompts, resource, resources, tool, tools,
};
use serde_json::json;

#[derive(Clone)]
struct Greeting(&'static str);

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

/// Greet someone with the server's greeting.
#[tool]
fn greet(ctx: &Context, State(Greeting(word)): State<Greeting>, name: String) -> String {
    let version = ctx.protocol_version();
    [format!("{word}, "), name, format!(", on {version}")].concat()
}

/// One user's profile.
#[resource("users://{id}/profile")]
fn profile(State(Greeting(word)): State<Greeting>, id: u32) -> String {
    format!("{word}, user {id}")
}

/// Ask for a review.
#[prompt]
fn review(ctx: &Context, code: String) -> String {
    let id = ctx.request_id();
    ["Review ".to_owned(), code, format!(" for request {id}")].concat()
}

async fn client() -> Client {
    let mcp = FastMCP::new("renamed")
        .state(Greeting("Hello"))
        .tools(tools![add, greet])
        .resources(resources![profile])
        .prompts(prompts![review]);
    Client::connect(&mcp).await.unwrap()
}

#[tokio::test]
async fn tools_expand_against_the_renamed_crate() {
    let client = client().await;

    let sum = client.call_tool("add", json!({ "a": 2, "b": 3 })).await;
    let greeting = client.call_tool("greet", json!({ "name": "Ada" })).await;

    assert_eq!(
        (
            sum.unwrap().data::<i64>().unwrap(),
            greeting.unwrap().text().map(str::to_owned)
        ),
        (5, Some("Hello, Ada, on 2026-07-28".to_owned()))
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_resource_expands_against_the_renamed_crate() {
    let client = client().await;

    let result = client.read_resource("users://7/profile").await.unwrap();

    assert_eq!(json!(result.contents)[0]["text"], json!("Hello, user 7"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_prompt_expands_against_the_renamed_crate() {
    let client = client().await;

    let result = client
        .get_prompt("review", json!({ "code": "x = 1" }))
        .await
        .unwrap();

    assert_eq!(
        serde_json::to_value(&result.messages[0]).unwrap()["content"]["text"],
        json!("Review x = 1 for request 1")
    );
    client.close().await.unwrap();
}
