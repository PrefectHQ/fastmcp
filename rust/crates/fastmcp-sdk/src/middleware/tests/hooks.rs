//! Which hooks each kind of request runs, and that a middleware with only
//! the default hooks changes nothing.

use std::collections::HashMap;

use rmcp::model::{ClientRequest, CustomRequest, Reference, ServerResult};
use rstest::rstest;
use serde_json::{Value, json};

use super::{Defaults, Recorder, Seen, echo};
use crate::{
    Context, FastMCP, ProtocolError,
    client::Client,
    extension::{Method, ServerExtension},
    middleware::{Middleware, RequestError},
    prompts::{Arguments, Prompt},
    protocol::ReadResourceRequestParams,
    resources::{Params, Resource},
};

/// An extension that serves `x/echo`, which has no hook of its own.
struct Echoes;

impl ServerExtension for Echoes {
    fn identifier(&self) -> &'static str {
        "test.example/echoes"
    }

    fn methods(&self) -> Vec<Method> {
        vec![Method::new(
            "x/echo",
            |_: Context, params: Value| async move { Ok::<_, ProtocolError>(params) },
        )]
    }
}

async fn note(_: Context, _: Params) -> String {
    "a note".to_owned()
}

/// A server with one of each component and `middleware`.
pub(super) fn full(middleware: impl Middleware) -> FastMCP {
    FastMCP::new("s")
        .tool(echo())
        .resource(Resource::new("file:///a", note).unwrap())
        .resource(Resource::new("file:///t/{id}", note).unwrap())
        .prompt(Prompt::new("p", |_: Context, _: Arguments| async { "hi" }))
        .extension(Echoes)
        .middleware(middleware)
}

/// A request of each kind the middleware sees.
#[derive(Clone, Copy, Debug)]
pub(super) enum Request {
    ListTools,
    CallTool,
    ListResources,
    ListTemplates,
    ReadResource,
    ListPrompts,
    GetPrompt,
    Complete,
    Custom,
}

/// Sends `request` and describes its outcome.
pub(super) async fn send(client: &Client, request: Request) -> String {
    match request {
        Request::ListTools => format!("{:?}", client.list_tools().await),
        Request::CallTool => format!("{:?}", client.call_tool_raw("echo", json!({})).await),
        Request::ListResources => format!("{:?}", client.list_resources().await),
        Request::ListTemplates => format!("{:?}", client.list_resource_templates().await),
        Request::ReadResource => format!("{:?}", client.read_resource("file:///a").await),
        Request::ListPrompts => format!("{:?}", client.list_prompts().await),
        Request::GetPrompt => format!("{:?}", client.get_prompt("p", json!({})).await),
        Request::Complete => {
            let reference = Reference::for_prompt("p");
            let completed = client.complete(reference, "a", "", HashMap::new()).await;
            format!("{completed:?}")
        }
        Request::Custom => {
            let request = CustomRequest::new("x/echo", Some(json!({ "k": 1 })));
            let peer = client.connection().service().peer();
            let sent = peer
                .send_request(ClientRequest::CustomRequest(request))
                .await;
            format!(
                "{:?}",
                sent.map(|result| matches!(result, ServerResult::CustomResult(_)))
            )
        }
    }
}

#[rstest]
#[case::list_tools(Request::ListTools, &["list_tools"])]
#[case::call_tool(Request::CallTool, &["call_tool"])]
#[case::list_resources(Request::ListResources, &["list_resources"])]
#[case::list_templates(Request::ListTemplates, &["list_resource_templates"])]
#[case::read_resource(Request::ReadResource, &["check_resource_access", "read_resource"])]
#[case::list_prompts(Request::ListPrompts, &["list_prompts"])]
#[case::get_prompt(Request::GetPrompt, &["get_prompt"])]
#[case::complete(Request::Complete, &["complete"])]
#[case::custom(Request::Custom, &[])]
#[tokio::test]
async fn each_request_runs_its_own_hook(#[case] request: Request, #[case] hooks: &[&str]) {
    let seen = Seen::default();
    let client = Client::connect(&full(Recorder::new("r", &seen)))
        .await
        .unwrap();
    seen.take();

    send(&client, request).await;
    client.close().await.unwrap();

    let typed = hooks.iter().map(|hook| format!("r {hook}"));
    let expected: Vec<String> = ["r message".to_owned(), "r request".to_owned()]
        .into_iter()
        .chain(typed)
        .chain(["r message out".to_owned()])
        .collect();
    assert_eq!(seen.take(), expected);
}

#[tokio::test]
async fn discovery_runs_its_own_hook() {
    let seen = Seen::default();

    let client = Client::connect(&full(Recorder::new("r", &seen)))
        .await
        .unwrap();
    client.close().await.unwrap();

    assert_eq!(
        seen.take(),
        ["r message", "r request", "r discover", "r message out"]
    );
}

#[rstest]
#[case::list_tools(Request::ListTools)]
#[case::call_tool(Request::CallTool)]
#[case::list_resources(Request::ListResources)]
#[case::list_templates(Request::ListTemplates)]
#[case::read_resource(Request::ReadResource)]
#[case::list_prompts(Request::ListPrompts)]
#[case::get_prompt(Request::GetPrompt)]
#[case::complete(Request::Complete)]
#[case::custom(Request::Custom)]
#[tokio::test]
async fn the_default_hooks_change_nothing(#[case] request: Request) {
    let plain = Client::connect(&full(Defaults)).await.unwrap();
    let bare = FastMCP::new("s")
        .tool(echo())
        .resource(Resource::new("file:///a", note).unwrap())
        .resource(Resource::new("file:///t/{id}", note).unwrap())
        .prompt(Prompt::new("p", |_: Context, _: Arguments| async { "hi" }))
        .extension(Echoes);
    let bare = Client::connect(&bare).await.unwrap();

    let outcomes = (send(&plain, request).await, send(&bare, request).await);
    plain.close().await.unwrap();
    bare.close().await.unwrap();

    assert_eq!(outcomes.0, outcomes.1);
}

/// Refuses every read.
struct Refuses;

impl Middleware for Refuses {
    fn check_resource_access(
        &self,
        _: &ReadResourceRequestParams,
        _: &Context,
    ) -> impl Future<Output = Result<(), RequestError>> + Send {
        std::future::ready(Err(RequestError::new("no access")))
    }
}

#[tokio::test]
async fn a_refused_read_skips_the_rest_of_the_chain() {
    let seen = Seen::default();
    let mcp = full(Refuses).middleware(Recorder::new("inner", &seen));
    let client = Client::connect(&mcp).await.unwrap();
    seen.take();

    let error = client.read_resource("file:///a").await.unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        (error.to_string(), seen.take()),
        ("no access (-32603)".to_owned(), vec![])
    );
}
