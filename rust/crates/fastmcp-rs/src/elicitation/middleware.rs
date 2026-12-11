//! Prompts and resources that ask for input run through the middleware
//! like any other request.

use std::sync::{Arc, Mutex};

use serde_json::{Value, json};

use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError},
    prompts::{Arguments, Prompt, PromptError},
    protocol::{
        ElicitResult, ElicitationAction, GetPromptRequestParams, GetPromptResponse,
        ReadResourceRequestParams, ReadResourceResponse,
    },
    resources::{Params, Resource, ResourceError},
    tools::{Tool, ToolError},
};

#[derive(serde::Deserialize, schemars::JsonSchema)]
struct Confirm {
    confirmed: bool,
}

#[derive(serde::Deserialize, schemars::JsonSchema)]
struct Empty {}

/// Records what each `prompts/get` and `resources/read` returned, and
/// whether the request carried answers.
#[derive(Clone, Default)]
struct Watches(Arc<Mutex<Vec<String>>>);

impl Watches {
    fn take(&self) -> Vec<String> {
        std::mem::take(&mut *self.0.lock().unwrap())
    }

    fn push(&self, entry: String) {
        self.0.lock().unwrap().push(entry);
    }
}

fn kind(requests_input: bool) -> &'static str {
    if requests_input {
        "input_required"
    } else {
        "complete"
    }
}

impl Middleware for Watches {
    async fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Result<GetPromptResponse, RequestError> {
        let answered = params.input_responses.is_some();
        let outcome = next.run(params, ctx).await;
        let shown = outcome.as_ref().map_or("error", |r| {
            kind(matches!(r, GetPromptResponse::InputRequired(_)))
        });
        self.push(format!("prompt answered={answered} {shown}"));
        outcome
    }

    async fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Result<ReadResourceResponse, RequestError> {
        let answered = params.input_responses.is_some();
        let outcome = next.run(params, ctx).await;
        let shown = outcome.as_ref().map_or("error", |r| {
            kind(matches!(r, ReadResourceResponse::InputRequired(_)))
        });
        self.push(format!("resource answered={answered} {shown}"));
        outcome
    }
}

fn server(watches: &Watches) -> FastMCP {
    let prompt = Prompt::new("ask", |ctx: Context, _: Arguments| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, PromptError>(format!("{:?}", answer.map(|confirm| confirm.confirmed)))
    });
    let resource = Resource::new("note://ask", |ctx: Context, _: Params| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, ResourceError>(format!("{:?}", answer.map(|confirm| confirm.confirmed)))
    })
    .unwrap();
    let tool = Tool::new("ask", |ctx: Context, _: Empty| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Sure?")?;
        Ok::<_, ToolError>(format!("{:?}", answer.map(|confirm| confirm.confirmed)))
    });
    FastMCP::new("s")
        .request_state_key("a-request-state-key-of-32-bytes!")
        .tool(tool)
        .prompt(prompt)
        .resource(resource)
        .middleware(watches.clone())
}

fn answering(content: Value) -> crate::client::ClientBuilder {
    Client::builder().on_elicitation(move |_| {
        let result = ElicitResult::new(ElicitationAction::Accept).with_content(content.clone());
        async move { result }
    })
}

#[tokio::test]
async fn the_middleware_sees_each_round_of_a_prompt_and_a_resource() {
    let watches = Watches::default();
    let client = answering(json!({ "confirmed": true }))
        .connect(&server(&watches))
        .await
        .unwrap();

    let prompt = client.get_prompt("ask", json!({})).await.unwrap();
    let resource = client.read_resource("note://ask").await.unwrap();
    let tool = client.call_tool("ask", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            json!(prompt.messages[0].content)["text"].clone(),
            json!(resource.contents[0])["text"].clone(),
            tool.text().map(str::to_owned),
            watches.take(),
        ),
        (
            json!("Accept(true)"),
            json!("Accept(true)"),
            Some("Accept(true)".to_owned()),
            vec![
                "prompt answered=false input_required".to_owned(),
                "prompt answered=true complete".to_owned(),
                "resource answered=false input_required".to_owned(),
                "resource answered=true complete".to_owned(),
            ]
        )
    );
}

/// The code and message a prompt, resource, and tool give for an answer
/// that breaks the form, on a server that masks error details.
async fn bad_answers(mask: bool) -> [String; 3] {
    let watches = Watches::default();
    let client = answering(json!({ "confirmed": "yes" }))
        .connect(&server(&watches).mask_error_details(mask))
        .await
        .unwrap();
    let prompt = client.get_prompt("ask", json!({})).await.unwrap_err();
    let resource = client.read_resource("note://ask").await.unwrap_err();
    let tool = client.call_tool("ask", json!({})).await.unwrap_err();
    client.close().await.unwrap();
    [prompt.to_string(), resource.to_string(), tool.to_string()]
}

#[rstest::rstest]
#[case::masked(true)]
#[case::unmasked(false)]
#[tokio::test]
async fn a_bad_answer_keeps_its_code_and_message_when_the_server_masks_errors(#[case] mask: bool) {
    let message = "the client's answer breaks the form: the field `confirmed` is not a boolean";

    let shown = bad_answers(mask).await;

    assert_eq!(
        shown,
        [
            format!("{message} (-32602)"),
            format!("{message} (-32602)"),
            message.to_owned(),
        ]
    );
}
