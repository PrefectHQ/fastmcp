//! Making values from the request's context.

use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

use crate::{
    AccessToken, Context, FastMCP, FromContext, State, client::Client, middleware::RequestError,
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

/// A value whose extractor reads the context's request id.
struct Numbered(String);

impl FromContext for Numbered {
    async fn from_context(ctx: &Context) -> Result<Self, RequestError> {
        tokio::task::yield_now().await;
        Ok(Self(format!("request {}", ctx.request_id())))
    }
}

async fn extracted<Fut>(body: impl Fn(Context) -> Fut + Send + Sync + 'static) -> String
where
    Fut: Future<Output = String> + Send + 'static,
{
    let tool = Tool::new("t", move |ctx: Context, _: Empty| body(ctx));
    let mcp = FastMCP::new("s").state(7_u8).tool(tool);
    let client = Client::connect(&mcp).await.unwrap();
    let result = client.call_tool("t", json!({})).await.unwrap();
    client.close().await.unwrap();
    result.text().unwrap().to_owned()
}

#[tokio::test]
async fn a_user_type_is_extracted_from_the_context() {
    let text = extracted(|ctx| async move {
        let Numbered(text) = ctx.extract().await.unwrap();
        text
    })
    .await;

    assert_eq!(text, "request 1");
}

#[tokio::test]
async fn state_and_context_are_extractable() {
    let text = extracted(|ctx| async move {
        let State(number): State<u8> = ctx.extract().await.unwrap();
        let again: Context = ctx.extract().await.unwrap();
        format!("{number} {}", again.method())
    })
    .await;

    assert_eq!(text, "7 tools/call");
}

#[tokio::test]
async fn missing_state_and_a_missing_token_are_errors() {
    let text = extracted(|ctx| async move {
        let state = ctx.extract::<State<u16>>().await.err().unwrap();
        let token = ctx.extract::<AccessToken>().await.err().unwrap();
        format!("{state} / {token}")
    })
    .await;

    assert_eq!(
        text,
        "no State<u16> was registered / the request has no access token"
    );
}

#[tokio::test]
async fn an_optional_extractor_turns_failure_into_none() {
    let text = extracted(|ctx| async move {
        let token: Option<AccessToken> = ctx.extract().await.unwrap();
        let state: Option<State<u8>> = ctx.extract().await.unwrap();
        format!("{} {}", token.is_none(), state.is_some())
    })
    .await;

    assert_eq!(text, "true true");
}
