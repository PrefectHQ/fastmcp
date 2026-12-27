//! Exercise a proxy with a real client on both sides.
#![cfg(feature = "proxy")]
#![expect(clippy::unwrap_used, reason = "a failed request fails its test")]

use fastmcp::{
    Context, FastMCP,
    client::Client,
    create_proxy,
    prompts::{Arguments, Prompt},
    protocol::{
        CallToolRequestParams, CallToolResponse, ElicitResult, ElicitationAction, JsonObject,
    },
    proxy::ProxyProvider,
    resources::{Params, Resource},
    tools::{Tool, ToolError},
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

async fn connect(server: &FastMCP) -> Client {
    Client::connect(server).await.unwrap()
}

fn backend() -> FastMCP {
    FastMCP::new("weather")
        .tool(Tool::new("forecast", |_: Context, _: JsonObject| async {
            "sunny"
        }))
        .resource(
            Resource::new("weather://today", |_: Context, _: Params| async { "clear" }).unwrap(),
        )
        .resource(
            Resource::new(
                "weather://city/{city}",
                |_: Context, p: Params| async move { p.get("city").unwrap().to_owned() },
            )
            .unwrap(),
        )
        .prompt(Prompt::new("ask", |_: Context, _: Arguments| async {
            "weather?"
        }))
}

#[tokio::test]
async fn a_proxy_serves_all_four_component_kinds() {
    let proxy = create_proxy(connect(&backend()).await);
    let client = connect(&proxy).await;

    assert_eq!(client.list_tools().await.unwrap()[0].name, "forecast");
    assert_eq!(
        client.list_resources().await.unwrap()[0].uri,
        "weather://today"
    );
    assert_eq!(
        client.list_resource_templates().await.unwrap()[0].uri_template,
        "weather://city/{city}"
    );
    assert_eq!(client.list_prompts().await.unwrap()[0].name, "ask");
    assert_eq!(
        client
            .call_tool("forecast", json!({}))
            .await
            .unwrap()
            .text(),
        Some("sunny")
    );
    let read = client.read_resource("weather://city/london").await.unwrap();
    assert_eq!(json!(read)["contents"][0]["text"], "london");
    let fixed = client.read_resource("weather://today").await.unwrap();
    assert_eq!(json!(fixed)["contents"][0]["text"], "clear");
    let prompt = client.get_prompt("ask", json!({})).await.unwrap();
    assert_eq!(json!(prompt)["messages"][0]["content"]["text"], "weather?");
    client.close().await.unwrap();
}

#[derive(JsonSchema, Deserialize)]
struct Answer {
    yes: bool,
}

fn asking() -> FastMCP {
    FastMCP::new("backend").tool(Tool::new(
        "confirm",
        |ctx: Context, _: JsonObject| async move {
            let prior = ctx.request_state::<String>();
            ctx.set_request_state(&"kept")?;
            let answer = ctx.elicit::<Answer>("ask", "Confirm?")?;
            Ok::<_, ToolError>(match answer {
                fastmcp::elicitation::Elicitation::Accept(a) if a.yes => prior.unwrap(),
                _ => "declined".into(),
            })
        },
    ))
}

#[rstest::rstest]
#[case::direct(create_proxy, "confirm")]
#[case::mounted(mounts, "one_confirm")]
#[tokio::test]
async fn an_input_round_reaches_the_original_client(
    #[case] front: fn(Client) -> FastMCP,
    #[case] name: &str,
) {
    let proxy = front(connect(&asking()).await);
    let client = Client::builder()
        .on_elicitation(|_| async {
            let mut answer = ElicitResult::new(ElicitationAction::Accept);
            answer.content = Some(json!({"yes":true}));
            answer
        })
        .connect(&proxy)
        .await
        .unwrap();
    assert_eq!(
        client.call_tool(name, json!({})).await.unwrap().text(),
        Some("kept")
    );
    client.close().await.unwrap();
}

fn aliases(client: Client) -> FastMCP {
    let proxy = ProxyProvider::new(client);
    FastMCP::new("front")
        .add_provider(proxy.clone(), Some("one"))
        .add_provider(proxy, Some("two"))
}

fn mounts(client: Client) -> FastMCP {
    let proxy = create_proxy(client);
    FastMCP::new("front")
        .mount(&proxy, Some("one"))
        .mount(&proxy, Some("two"))
}

#[rstest::rstest]
#[case::providers(aliases)]
#[case::mounts(mounts)]
#[tokio::test]
async fn a_continuation_belongs_to_the_outer_name(#[case] front: fn(Client) -> FastMCP) {
    let gateway = front(connect(&asking()).await);
    let client = Client::builder()
        .on_elicitation(|_| async { ElicitResult::new(ElicitationAction::Decline) })
        .connect(&gateway)
        .await
        .unwrap();
    let first = client
        .peer()
        .call_tool_once(CallToolRequestParams::new("one_confirm"))
        .await
        .unwrap();
    let CallToolResponse::InputRequired(ask) = first else {
        unreachable!()
    };
    let mut next = CallToolRequestParams::new("two_confirm");
    next.request_state = ask.request_state;
    let error = client.peer().call_tool_once(next).await.unwrap_err();
    assert!(
        error
            .to_string()
            .contains("Invalid or expired requestState"),
        "{error}"
    );
    client.close().await.unwrap();
}
mod catalogs;
mod targets;

#[tokio::test]
#[expect(deprecated, reason = "logging remains supported for 2026-07-28")]
async fn logs_and_progress_reach_the_caller() {
    use tokio::{
        sync::mpsc::unbounded_channel,
        time::{Duration, timeout},
    };
    let backend = FastMCP::new("worker").tool(Tool::new(
        "work",
        |ctx: Context, _: JsonObject| async move {
            ctx.info("running").await;
            ctx.report_progress(1., Some(2.), Some("halfway")).await;
            "done"
        },
    ));
    let (tx, mut logs) = unbounded_channel();
    let (progress, mut steps) = unbounded_channel();
    let proxy = create_proxy(connect(&backend).await);
    let client = Client::builder()
        .on_log(move |m| tx.send(m.data).unwrap())
        .on_progress(move |p| progress.send(p.message).unwrap())
        .connect(&proxy)
        .await
        .unwrap();
    client.call_tool("work", json!({})).await.unwrap();
    assert_eq!(
        timeout(Duration::from_secs(2), logs.recv()).await.unwrap(),
        Some(json!({"msg":"running","extra":null}))
    );
    assert_eq!(
        timeout(Duration::from_secs(2), steps.recv()).await.unwrap(),
        Some(Some("halfway".to_owned()))
    );
    client.close().await.unwrap();
}
mod failures;

#[tokio::test]
async fn an_input_round_on_reads_and_prompts_reaches_the_original_client() {
    let backend = FastMCP::new("ask")
        .resource(
            Resource::new("ask://read", |ctx: Context, _: Params| async move {
                ctx.elicit::<Answer>("a", "Read?")?;
                Ok::<_, fastmcp::resources::ResourceError>("read")
            })
            .unwrap(),
        )
        .prompt(Prompt::new(
            "ask",
            |ctx: Context, _: Arguments| async move {
                ctx.elicit::<Answer>("a", "Write?")?;
                Ok::<_, fastmcp::prompts::PromptError>("rendered")
            },
        ));
    let proxy = create_proxy(connect(&backend).await);
    let client = Client::builder()
        .on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({"yes":true}))
        })
        .connect(&proxy)
        .await
        .unwrap();
    let text = client.read_resource("ask://read").await.unwrap();
    assert_eq!(json!(text)["contents"][0]["text"], "read");
    let prompt = client.get_prompt("ask", json!({})).await.unwrap();
    assert_eq!(json!(prompt)["messages"][0]["content"]["text"], "rendered");
    client.close().await.unwrap();
}

mod notifications;
