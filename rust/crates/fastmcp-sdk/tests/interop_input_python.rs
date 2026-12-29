//! Python's `fastmcp` client answers every kind of input request that a
//! fastmcp-sdk server sends: forms with titled choices, multi-select and
//! limits, URL requests, sampling, and roots, from tools, a prompt, and a
//! resource.  The Python peer is `interop/input_python.py`, run with
//! `uv run --script`, which installs the `fastmcp` version pinned in the
//! script.  The test is ignored because it needs uv and network access;
//! `just interop` runs it.

#![cfg(all(feature = "http-client", feature = "http-server"))]
#![expect(
    deprecated,
    reason = "2026-07-28 deprecates sampling and roots, which the peer answers"
)]
#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{process::Stdio, time::Duration};

use fastmcp::{
    Context, FastMCP,
    elicitation::{Choice, Elicitation, InputRequired},
    prompts::{Arguments, Prompt, PromptError},
    protocol::{
        CreateMessageRequest, CreateMessageRequestParams, CreateMessageResult, ElicitRequest,
        ElicitRequestParams, ElicitResult, InputRequest, ListRootsRequest, ListRootsResult,
        SamplingMessage,
    },
    resources::{Params, Resource, ResourceError},
    tools::{Tool, ToolError},
    transport::HttpConfig,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::{net::TcpListener, process::Command, sync::oneshot};

const SCRIPT: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../../interop/input_python.py");

#[derive(Deserialize, JsonSchema, Debug)]
enum Priority {
    #[schemars(title = "Low priority")]
    Low,
    #[schemars(title = "High priority")]
    High,
}

#[derive(Deserialize, JsonSchema, Debug)]
#[expect(dead_code, reason = "Debug prints the fields")]
struct Ticket {
    #[schemars(length(min = 3, max = 80))]
    title: String,
    #[schemars(email)]
    contact: String,
    priority: Priority,
    #[schemars(length(min = 1, max = 2))]
    areas: Vec<Priority>,
    #[schemars(range(min = 1, max = 5))]
    severity: Option<u8>,
}

#[derive(Deserialize, JsonSchema, Debug)]
struct Name {
    name: String,
}

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn tool(name: &str, run: fn(&Context) -> Result<String, ToolError>) -> Tool {
    Tool::new(name, move |ctx: Context, _: Empty| async move { run(&ctx) })
}

fn sampling(text: &str) -> InputRequest {
    let params = CreateMessageRequestParams::new(vec![SamplingMessage::user_text(text)], 20);
    InputRequest::CreateMessage(CreateMessageRequest::new(params))
}

fn sampled(answer: &CreateMessageResult) -> String {
    let content = answer.message.content.first().unwrap();
    content.as_text().unwrap().text.clone()
}

fn rooted(answer: &ListRootsResult) -> String {
    let uris: Vec<&str> = answer.roots.iter().map(|root| root.uri.as_str()).collect();
    uris.join(",")
}

fn ask(requests: [(&str, InputRequest); 3]) -> ToolError {
    let requests = requests.map(|(key, request)| (key.to_owned(), request));
    ToolError::input_required(InputRequired::new(requests))
}

fn server() -> FastMCP {
    let greet = Prompt::new("greet", |ctx: Context, _: Arguments| async move {
        let Elicitation::Accept(Name { name }) = ctx.elicit::<Name>("name", "Who?")? else {
            return Ok::<_, PromptError>("Hello, stranger.".to_owned());
        };
        Ok(format!("Hello, {name}."))
    });
    let note = Resource::new("note://{id}", |ctx: Context, params: Params| async move {
        let id: String = params.parse("id")?;
        let Elicitation::Accept(Name { name }) = ctx.elicit::<Name>("name", "Who?")? else {
            return Ok::<_, ResourceError>(format!("note {id} for nobody"));
        };
        Ok(format!("note {id} for {name}"))
    })
    .unwrap();
    FastMCP::new("Rust Input")
        .tool(tool("form", |ctx| {
            let answer = ctx.elicit::<Ticket>("ticket", "Describe it")?;
            Ok(format!("{answer:?}"))
        }))
        .tool(tool("choice", |ctx| {
            let choices = [Choice::titled("stg", "Staging"), Choice::new("prd")];
            Ok(format!(
                "{:?}",
                ctx.elicit_choice("env", "Where?", choices)?
            ))
        }))
        .tool(tool("choices", |ctx| {
            let choices = [Choice::titled("api", "API"), Choice::new("ui")];
            Ok(format!(
                "{:?}",
                ctx.elicit_choices("areas", "Which?", choices)?
            ))
        }))
        .tool(tool("confirm", |ctx| {
            Ok(format!("{:?}", ctx.elicit_value::<bool>("sure", "Sure?")?))
        }))
        .tool(tool("url", |ctx| {
            let url = "https://example.com/consent";
            Ok(format!(
                "{:?}",
                ctx.elicit_url("consent", "Connect your calendar.", url)?
            ))
        }))
        .tool(tool("sample", |ctx| {
            let Some(answer) = ctx.input_response::<CreateMessageResult>("capital") else {
                let request = sampling("Capital of France?");
                return Err(ToolError::input_required(InputRequired::new([(
                    "capital".to_owned(),
                    request,
                )])));
            };
            Ok(sampled(&answer))
        }))
        .tool(tool("roots", |ctx| {
            let Some(answer) = ctx.input_response::<ListRootsResult>("roots") else {
                let request = InputRequest::ListRoots(ListRootsRequest::default());
                return Err(ToolError::input_required(InputRequired::new([(
                    "roots".to_owned(),
                    request,
                )])));
            };
            Ok(rooted(&answer))
        }))
        .tool(tool("multiple", |ctx| {
            let name = ctx.input_response::<ElicitResult>("name");
            let greeting = ctx.input_response::<CreateMessageResult>("greeting");
            let roots = ctx.input_response::<ListRootsResult>("roots");
            let (Some(name), Some(greeting), Some(roots)) = (name, greeting, roots) else {
                let schema = fastmcp::protocol::ElicitationSchema::from_type::<Name>()?;
                let form = ElicitRequestParams::FormElicitationParams {
                    meta: None,
                    message: "What is your name?".to_owned(),
                    requested_schema: schema,
                };
                return Err(ask([
                    ("name", InputRequest::Elicitation(ElicitRequest::new(form))),
                    ("greeting", sampling("Greet me")),
                    (
                        "roots",
                        InputRequest::ListRoots(ListRootsRequest::default()),
                    ),
                ]));
            };
            let who = name.content.unwrap()["name"].as_str().unwrap().to_owned();
            Ok(format!(
                "{} from {who} in {}",
                sampled(&greeting),
                rooted(&roots)
            ))
        }))
        .prompt(greet)
        .resource(note)
}

/// Serves the Rust server over HTTP on a free port, runs the Python client
/// against it, and decodes the JSON it prints.
async fn python() -> Value {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let mcp = server();
    let serving = tokio::spawn(async move {
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });

    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", SCRIPT, &url])
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    let output = tokio::time::timeout(Duration::from_secs(180), command.output()).await;
    drop(stop);
    tokio::time::timeout(Duration::from_secs(30), serving)
        .await
        .unwrap()
        .unwrap()
        .unwrap();

    let output = output.unwrap().unwrap();
    assert!(
        output.status.success(),
        "the Python peer exited with {}",
        output.status
    );
    serde_json::from_slice(&output.stdout).unwrap()
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_python_client_answers_every_kind_of_input_request() {
    let seen = python().await;

    assert_eq!(
        seen,
        json!({
            "form": "Accept(Ticket { title: \"Login fails\", contact: \"ada@example.com\", priority: High, areas: [Low], severity: Some(2) })",
            "choice": "Accept(\"stg\")",
            "choices": "Accept([\"ui\", \"api\"])",
            "confirm": "Accept(true)",
            "url": "Accept(())",
            "sample": "Paris",
            "roots": "file:///work/a,file:///work/b",
            "multiple": "Paris from Ada in file:///work/a,file:///work/b",
            "prompt": "Hello, Ada.",
            "resource": "note 7 for Ada",
            "asked": [
                { "message": "Connect your calendar.", "url": "https://example.com/consent" },
                {
                    "message": "Describe it",
                    "properties": ["areas", "contact", "priority", "severity", "title"],
                },
                { "message": "Sure?", "properties": ["value"] },
                { "message": "What is your name?", "properties": ["name"] },
                { "message": "Where?", "properties": ["value"] },
                { "message": "Which?", "properties": ["value"] },
                { "message": "Who?", "properties": ["name"] },
                { "message": "Who?", "properties": ["name"] },
                { "sampling": "Capital of France?" },
                { "sampling": "Greet me" },
            ],
        })
    );
}
