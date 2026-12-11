//! A sealed state opens only for the principal it was sealed for.

#![expect(
    clippy::unwrap_used,
    reason = "a failed unwrap fails the test the same way an assertion does"
)]

use axum::body::Body;
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tower::ServiceExt;

use crate::{
    AccessToken, Context, FastMCP,
    tools::{Tool, ToolError},
};

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn service() -> crate::transport::HttpService {
    let ask = Tool::new("ask", |ctx: Context, _: Empty| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, ToolError>(format!("{:?}", answer.map(|confirm| confirm.confirmed)))
    });
    FastMCP::new("s")
        .request_state_key("a-request-state-key-of-32-bytes!")
        .tool(ask)
        .http_service()
        .unwrap()
}

fn token(client: &str, subject: Option<&str>, issuer: Option<&str>) -> AccessToken {
    let mut token = AccessToken::new("t", client, []);
    token.subject = subject.map(str::to_owned);
    if let Some(issuer) = issuer {
        token.claims.insert("iss".into(), issuer.into());
    }
    token
}

/// One `tools/call` of `ask` as `principal`, with the extra `params`, and
/// the JSON-RPC response.
async fn call(principal: Option<AccessToken>, extra: Value) -> Value {
    let mut params = json!({
        "name": "ask",
        "arguments": {},
        "_meta": {
            "io.modelcontextprotocol/protocolVersion": "2026-07-28",
            "io.modelcontextprotocol/clientInfo": { "name": "test", "version": "1" },
            "io.modelcontextprotocol/clientCapabilities": { "elicitation": { "form": {} } },
        },
    });
    params
        .as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    let body = json!({ "jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params });
    let mut request = http::Request::post("/mcp")
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/call")
        .header("mcp-name", "ask")
        .body(Body::from(body.to_string()))
        .unwrap();
    if let Some(principal) = principal {
        request.extensions_mut().insert(principal);
    }
    let response = service().oneshot(request).await.unwrap();
    let bytes = axum::body::to_bytes(Body::new(response.into_body()), usize::MAX)
        .await
        .unwrap();
    let text = String::from_utf8(bytes.to_vec()).unwrap();
    let json = &text[text.find('{').unwrap()..];
    serde_json::from_str(json.lines().next().unwrap()).unwrap()
}

/// Asks as `first`, answers as `second`, and returns the response to the
/// answer.
async fn answered_by(first: Option<AccessToken>, second: Option<AccessToken>) -> Value {
    let asked = call(first, json!({})).await;
    let state = asked["result"]["requestState"].clone();
    let answers = json!({ "confirm": { "action": "accept", "content": { "confirmed": true } } });
    call(
        second,
        json!({ "requestState": state, "inputResponses": answers }),
    )
    .await
}

#[tokio::test]
async fn a_state_opens_for_the_principal_it_was_sealed_for() {
    let me = || Some(token("c", Some("s"), Some("https://idp")));

    let response = answered_by(me(), me()).await;

    assert_eq!(response["result"]["content"][0]["text"], "Accept(true)");
}

#[tokio::test]
async fn a_state_opens_when_nobody_is_authenticated() {
    let response = answered_by(None, None).await;

    assert_eq!(response["result"]["content"][0]["text"], "Accept(true)");
}

#[rstest]
#[case::other_client(token("c", Some("s"), Some("i")), token("d", Some("s"), Some("i")))]
#[case::other_subject(token("c", Some("s"), Some("i")), token("c", Some("t"), Some("i")))]
#[case::other_issuer(token("c", Some("s"), Some("i")), token("c", Some("s"), Some("j")))]
#[case::no_subject(token("c", Some("s"), None), token("c", None, None))]
#[tokio::test]
async fn a_state_does_not_open_for_another_principal(
    #[case] sealed_for: AccessToken,
    #[case] presented_by: AccessToken,
) {
    let response = answered_by(Some(sealed_for), Some(presented_by)).await;

    assert_eq!(response["error"]["code"], -32602);
}

#[rstest]
#[case::token_to_none(Some(token("c", None, None)), None)]
#[case::none_to_token(None, Some(token("c", None, None)))]
#[tokio::test]
async fn a_state_does_not_cross_between_authenticated_and_not(
    #[case] sealed_for: Option<AccessToken>,
    #[case] presented_by: Option<AccessToken>,
) {
    let response = answered_by(sealed_for, presented_by).await;

    assert_eq!(response["error"]["code"], -32602);
}
