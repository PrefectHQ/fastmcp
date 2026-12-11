//! Mounted servers, providers, namespaces, and duplicate names, through the
//! in-memory client.

#![expect(
    clippy::unwrap_used,
    clippy::panic,
    reason = "test helpers fail the test the same way the tests do"
)]
#![expect(
    clippy::unused_async_trait_impl,
    reason = "the test providers and middleware answer at once, without awaiting"
)]

use std::sync::{
    Arc, Mutex,
    atomic::{AtomicUsize, Ordering},
};

use fastmcp::{
    Context, Error, FastMCP,
    client::Client,
    elicitation::Elicitation,
    middleware::{Middleware, Next, RequestError},
    prompts::{Arguments, Prompt},
    protocol::{
        self, CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock,
        GetPromptRequestParams, GetPromptResponse, JsonObject, ReadResourceRequestParams,
        ReadResourceResponse,
    },
    providers::{OnDuplicate, Provider},
    resources::{Params, Resource},
    tools::{Tool, ToolError},
};
use rstest::rstest;
use serde_json::{Value, json};

#[cfg(feature = "http-client")]
mod auth;
mod checks;
#[cfg(feature = "http-client")]
mod completion;
mod listen;
mod lookups;
mod lookups_auth;
mod metadata;
mod renames;
mod skills;

fn echo(name: &str) -> Tool {
    let reply = name.to_owned();
    Tool::new(name, move |_: Context, _: JsonObject| {
        let reply = reply.clone();
        async move { reply }
    })
}

fn failing(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: JsonObject| async {
        Err::<String, _>(std::io::Error::other("disk on fire"))
    })
}

fn weather() -> FastMCP {
    FastMCP::new("weather")
        .tool(echo("forecast"))
        .resource(Resource::new("data://today", |_: Context, _: Params| async { "sunny" }).unwrap())
        .resource(
            Resource::new(
                "data://city/{name}",
                |_: Context, params: Params| async move {
                    format!("weather in {}", params.get("name").unwrap())
                },
            )
            .unwrap(),
        )
        .prompt(Prompt::new("ask", |_: Context, _: Arguments| async {
            "what is the weather?"
        }))
}

fn text(result: &CallToolResult) -> String {
    result.content[0].as_text().unwrap().text.clone()
}

fn read_text(result: &protocol::ReadResourceResult) -> (String, String) {
    match &result.contents[0] {
        protocol::ResourceContents::TextResourceContents { uri, text, .. } => {
            (uri.clone(), text.clone())
        }
        other => panic!("not text: {other:?}"),
    }
}

async fn connect(mcp: &FastMCP) -> Client {
    Client::connect(mcp).await.unwrap()
}

#[rstest]
#[case::namespaced(Some("weather"), "weather_forecast")]
#[case::bare(None, "forecast")]
#[case::empty(Some(""), "forecast")]
#[tokio::test]
async fn a_mounted_tool_is_listed_and_called_under_its_parent(
    #[case] namespace: Option<&str>,
    #[case] name: &str,
) {
    let parent = FastMCP::new("parent")
        .tool(echo("local"))
        .mount(&weather(), namespace);
    let client = connect(&parent).await;

    let tools = client.list_tools().await.unwrap();
    let called = client.call_tool_raw(name, json!({})).await.unwrap();
    client.close().await.unwrap();

    let mut names: Vec<_> = tools.iter().map(|tool| tool.name.to_string()).collect();
    names.sort();
    let mut expected = vec!["local".to_owned(), name.to_owned()];
    expected.sort();
    assert_eq!((names, text(&called)), (expected, "forecast".to_owned()));
}

#[tokio::test]
async fn a_mounted_servers_resources_and_prompts_are_namespaced() {
    let parent = FastMCP::new("parent").mount(&weather(), Some("weather"));
    let client = connect(&parent).await;

    let resources = client.list_resources().await.unwrap();
    let templates = client.list_resource_templates().await.unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let fixed = client.read_resource("data://weather/today").await.unwrap();
    let from_template = client
        .read_resource("data://weather/city/oslo")
        .await
        .unwrap();
    let prompt = client.get_prompt("weather_ask", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            resources.iter().map(|r| r.uri.clone()).collect::<Vec<_>>(),
            templates
                .iter()
                .map(|t| t.uri_template.clone())
                .collect::<Vec<_>>(),
            prompts.iter().map(|p| p.name.clone()).collect::<Vec<_>>(),
        ),
        (
            vec!["data://weather/today".to_owned()],
            vec!["data://weather/city/{name}".to_owned()],
            vec!["weather_ask".to_owned()],
        )
    );
    assert_eq!(
        (
            read_text(&fixed),
            read_text(&from_template),
            prompt.messages.len()
        ),
        (
            ("data://weather/today".to_owned(), "sunny".to_owned()),
            (
                "data://weather/city/oslo".to_owned(),
                "weather in oslo".to_owned()
            ),
            1
        )
    );
}

#[rstest]
#[case::tool_outside("forecast")]
#[case::other_namespace("news_forecast")]
#[tokio::test]
async fn a_name_outside_the_namespace_is_unknown(#[case] name: &str) {
    let parent = FastMCP::new("parent").mount(&weather(), Some("weather"));
    let client = connect(&parent).await;

    let error = client.call_tool_raw(name, json!({})).await.unwrap_err();
    let read = client.read_resource("data://today").await.unwrap_err();
    let prompt = client.get_prompt("ask", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        [error.to_string(), read.to_string(), prompt.to_string()],
        [
            format!("unknown tool: {name} (-32602)"),
            "unknown resource: data://today (-32602)".to_owned(),
            "unknown prompt: ask (-32602)".to_owned(),
        ]
    );
}

#[tokio::test]
async fn the_parents_own_component_wins_over_a_mounted_one() {
    let parent = FastMCP::new("parent")
        .tool(Tool::new("forecast", |_: Context, _: JsonObject| async {
            "parent"
        }))
        .mount(&weather(), None);
    let client = connect(&parent).await;

    let tools = client.list_tools().await.unwrap();
    let called = client.call_tool_raw("forecast", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!((tools.len(), text(&called)), (1, "parent".to_owned()));
}

#[tokio::test]
async fn a_tool_added_to_the_child_after_serving_is_listed_and_announced() {
    let child = FastMCP::new("child");
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let mut changes = parent.handle().subscribe();
    let client = connect(&parent).await;

    child.handle().add_tool(echo("late")).unwrap();
    let announced = changes.recv().await;
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            announced.map(|changed| changed.tools),
            tools[0].name.to_string()
        ),
        (Some(true), "c_late".to_owned())
    );
}

/// Refuses every `tools/call`, and counts the lists it sees.
#[derive(Default)]
struct Gate {
    lists: Arc<AtomicUsize>,
}

impl Middleware for Gate {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        _: Context,
        _: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        Err(RequestError::new(format!(
            "the gate refused {}",
            params.name
        )))
    }

    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<protocol::Tool>>,
    ) -> Result<Vec<protocol::Tool>, RequestError> {
        self.lists.fetch_add(1, Ordering::Relaxed);
        next.run((), ctx).await
    }
}

#[rstest]
#[tokio::test]
async fn a_child_runs_its_middleware_on_a_call_under_its_own_name(
    #[values(false, true)] child_masks: bool,
) {
    let child = FastMCP::new("child")
        .tool(echo("t"))
        .middleware(Gate::default())
        .mask_error_details(child_masks);
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("c_t", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (called.is_error, text(&called)),
        (Some(true), "the gate refused t".to_owned())
    );
}

#[tokio::test]
async fn a_call_runs_no_list_middleware_of_a_grandchild() {
    let lists = Arc::new(AtomicUsize::new(0));
    let grandchild = FastMCP::new("grandchild").tool(echo("g")).middleware(Gate {
        lists: Arc::clone(&lists),
    });
    let child = FastMCP::new("child").mount(&grandchild, Some("gr"));
    let parent = FastMCP::new("parent").mount(&child, Some("ch"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("ch_gr_g", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (text(&called), lists.load(Ordering::Relaxed)),
        ("the gate refused g".to_owned(), 0)
    );
}

/// Records the server each handler sees, by name.
fn naming() -> Tool {
    Tool::new("who", |ctx: Context, _: JsonObject| async move {
        ctx.server().name()
    })
}

#[tokio::test]
async fn a_mounted_handler_sees_its_own_server() {
    let child = FastMCP::new("child").tool(naming());
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("c_who", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&called), "child");
}

#[rstest]
#[case::child_masks(true, false, "Error calling tool 'boom'")]
#[case::parent_masks(false, true, "Error calling tool 'c_boom'")]
#[case::neither(false, false, "disk on fire")]
#[tokio::test]
async fn masking_follows_the_child_and_then_the_parent(
    #[case] child_masks: bool,
    #[case] parent_masks: bool,
    #[case] expected: &str,
) {
    let child = FastMCP::new("child")
        .tool(failing("boom"))
        .mask_error_details(child_masks);
    let parent = FastMCP::new("parent")
        .mask_error_details(parent_masks)
        .mount(&child, Some("c"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("c_boom", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (called.is_error, text(&called)),
        (Some(true), expected.to_owned())
    );
}

#[tokio::test]
async fn a_child_that_masks_hides_details_from_the_parents_middleware() {
    let seen = Arc::new(Mutex::new(None));
    let child = FastMCP::new("child")
        .tool(failing("boom"))
        .mask_error_details(true);
    let parent = FastMCP::new("parent")
        .middleware(Witness(Arc::clone(&seen)))
        .mount(&child, Some("c"));
    let client = connect(&parent).await;

    client.call_tool_raw("c_boom", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        seen.lock().unwrap().clone(),
        Some("Error calling tool 'boom'".to_owned())
    );
}

#[tokio::test]
async fn a_masked_failure_below_names_the_component_as_the_masking_server_knows_it() {
    let grandchild = FastMCP::new("grandchild")
        .tool(failing("boom"))
        .resource(
            Resource::new("data://boom", |_: Context, _: Params| async {
                Err::<String, _>(std::io::Error::other("disk on fire"))
            })
            .unwrap(),
        )
        .mask_error_details(true);
    let child = FastMCP::new("child").mount(&grandchild, Some("g"));
    let parent = FastMCP::new("parent").mount(&child, Some("c"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("c_g_boom", json!({})).await.unwrap();
    let read = client.read_resource("data://c/g/boom").await.unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        (text(&called), read.to_string()),
        (
            "Error calling tool 'boom'".to_owned(),
            "Error reading resource 'data://boom' (-32603)".to_owned()
        )
    );
}

/// Refuses every prompt with the error it makes.
struct Closed(fn() -> RequestError);

impl Middleware for Closed {
    async fn on_get_prompt(
        &self,
        _: GetPromptRequestParams,
        _: Context,
        _: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Result<GetPromptResponse, RequestError> {
        Err((self.0)())
    }
}

#[rstest]
#[case::message(|| RequestError::new("closed"), "closed (-32603)")]
#[case::protocol(
    || RequestError::protocol(fastmcp::ProtocolError::invalid_params("closed")),
    "closed (-32602)"
)]
#[tokio::test]
async fn a_child_that_masks_passes_its_middlewares_refusal_through(
    #[case] refusal: fn() -> RequestError,
    #[case] expected: &str,
) {
    let child = weather()
        .middleware(Closed(refusal))
        .mask_error_details(true);
    let parent = FastMCP::new("parent").mount(&child, Some("w"));
    let client = connect(&parent).await;

    let got = client.get_prompt("w_ask", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert_eq!(got.to_string(), expected);
}

/// Records the error text of each failed call it sees.
struct Witness(Arc<Mutex<Option<String>>>);

impl Middleware for Witness {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let outcome = next.run(params, ctx).await;
        if let Err(error) = &outcome {
            *self.0.lock().unwrap() = Some(error.to_string());
        }
        outcome
    }
}

#[rstest]
#[case::itself(false)]
#[case::through_a_child(true)]
#[test]
fn a_mount_that_loops_is_refused(#[case] through_child: bool) {
    let parent = FastMCP::new("parent");
    let child = FastMCP::new("child");
    let target = if through_child {
        parent.handle().mount(&child, None).unwrap();
        child.handle()
    } else {
        parent.handle()
    };

    let error = target.mount(&parent, None).unwrap_err();

    assert!(matches!(error, Error::MountLoop { .. }), "{error}");
}

#[test]
fn a_server_mounted_twice_below_is_no_loop() {
    let leaf = FastMCP::new("leaf");
    let left = FastMCP::new("left").mount(&leaf, None);
    let right = FastMCP::new("right").mount(&leaf, None);

    let mounted = FastMCP::new("top").handle().mount(&left, Some("l")).and(
        FastMCP::new("top2")
            .mount(&left, None)
            .handle()
            .mount(&right, None),
    );

    assert!(mounted.is_ok());
}

/// A provider that serves one tool, one resource, and one template from
/// memory, and records its lifespan.
#[derive(Clone, Default)]
struct Memory {
    events: Arc<Mutex<Vec<&'static str>>>,
    fail_list: bool,
}

impl Provider for Memory {
    async fn list_tools(&self, _: &Context) -> Result<Vec<protocol::Tool>, RequestError> {
        if self.fail_list {
            return Err(RequestError::new("the store is down"));
        }
        let schema = json!({"type": "object"}).as_object().cloned().unwrap();
        Ok(vec![protocol::Tool::new(
            "stored",
            "A stored tool.",
            Arc::new(schema),
        )])
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        _: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        let text = format!("stored {}", params.name);
        Ok((params.name == "stored")
            .then(|| CallToolResult::success(vec![ContentBlock::text(text)]).into()))
    }

    async fn list_resources(&self, _: &Context) -> Result<Vec<protocol::Resource>, RequestError> {
        Ok(vec![protocol::Resource::new("mem://kept", "kept")])
    }

    async fn list_resource_templates(
        &self,
        _: &Context,
    ) -> Result<Vec<protocol::ResourceTemplate>, RequestError> {
        let template = protocol::ResourceTemplate::new("mem://items/{id}", "items");
        Ok(vec![template])
    }

    async fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        _: Context,
    ) -> Result<Option<ReadResourceResponse>, RequestError> {
        let contents = protocol::ResourceContents::text("kept", params.uri.clone());
        let read = protocol::ReadResourceResult::new(vec![contents]);
        let served = params.uri == "mem://kept" || params.uri.starts_with("mem://items/");
        Ok(served.then(|| read.into()))
    }

    async fn start(&self) -> Result<(), fastmcp::extension::StartError> {
        self.events.lock().unwrap().push("start");
        Ok(())
    }

    async fn stop(&self) {
        self.events.lock().unwrap().push("stop");
    }
}

#[rstest]
#[case::bare(None, "stored")]
#[case::namespaced(Some("m"), "m_stored")]
#[tokio::test]
async fn a_providers_tool_is_listed_and_called(
    #[case] namespace: Option<&str>,
    #[case] name: &str,
) {
    let parent = FastMCP::new("parent").add_provider(Memory::default(), namespace);
    let client = connect(&parent).await;

    let tools = client.list_tools().await.unwrap();
    let called = client.call_tool_raw(name, json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (tools[0].name.to_string(), text(&called)),
        (name.to_owned(), "stored stored".to_owned())
    );
}

#[rstest]
#[case::fixed("mem://m/kept")]
#[case::templated("mem://m/items/7")]
#[tokio::test]
async fn a_providers_resource_is_read_with_the_uri_the_client_read(#[case] uri: &str) {
    let parent = FastMCP::new("parent").add_provider(Memory::default(), Some("m"));
    let client = connect(&parent).await;

    let read = client.read_resource(uri).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(read_text(&read), (uri.to_owned(), "kept".to_owned()));
}

#[tokio::test]
async fn a_provider_whose_list_fails_is_left_out_of_the_list() {
    let failing = Memory {
        fail_list: true,
        ..Memory::default()
    };
    let parent = FastMCP::new("parent")
        .add_provider(failing, Some("down"))
        .add_provider(Memory::default(), Some("up"));
    let client = connect(&parent).await;

    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let names: Vec<_> = tools.iter().map(|tool| tool.name.to_string()).collect();
    assert_eq!(names, ["up_stored"]);
}

#[tokio::test]
async fn a_provider_starts_and_stops_with_the_server() {
    let memory = Memory::default();
    let parent = FastMCP::new("parent").add_provider(memory.clone(), None);

    let running = parent.start().await.unwrap();
    let started = memory.events.lock().unwrap().clone();
    running.stop().await;

    assert_eq!(
        (started, memory.events.lock().unwrap().clone()),
        (vec!["start"], vec!["start", "stop"])
    );
}

#[tokio::test]
async fn a_child_served_on_its_own_keeps_running_when_its_parent_stops() {
    let memory = Memory::default();
    let child = FastMCP::new("child").add_provider(memory.clone(), None);
    let parent = FastMCP::new("parent").mount(&child, None);

    let own = child.start().await.unwrap();
    let mounted = parent.start().await.unwrap();
    mounted.stop().await;
    let after_parent = memory.events.lock().unwrap().clone();
    own.stop().await;

    assert_eq!(
        (after_parent, memory.events.lock().unwrap().clone()),
        (vec!["start"], vec!["start", "stop"])
    );
}

#[rstest]
#[case::warn(OnDuplicate::Warn, "second")]
#[case::replace(OnDuplicate::Replace, "second")]
#[case::ignore(OnDuplicate::Ignore, "first")]
#[tokio::test]
async fn a_duplicate_tool_follows_the_policy(#[case] policy: OnDuplicate, #[case] kept: &str) {
    let first = Tool::new("t", |_: Context, _: JsonObject| async { "first" });
    let second = Tool::new("t", |_: Context, _: JsonObject| async { "second" });
    let mcp = FastMCP::new("s")
        .on_duplicate(policy)
        .tool(first)
        .tool(second);
    let client = connect(&mcp).await;

    let called = client.call_tool_raw("t", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&called), kept);
}

#[rstest]
#[case::tool("tool")]
#[case::resource("resource")]
#[case::prompt("prompt")]
#[test]
fn the_handle_refuses_a_duplicate_under_the_error_policy(#[case] kind: &str) {
    let mcp = FastMCP::new("s").on_duplicate(OnDuplicate::Error);
    let handle = mcp.handle();
    let add = || match kind {
        "tool" => handle.add_tool(echo("x")),
        "resource" => handle
            .add_resource(Resource::new("data://x", |_: Context, _: Params| async { "" }).unwrap()),
        _ => handle.add_prompt(Prompt::new("x", |_: Context, _: Arguments| async { "" })),
    };

    let (first, second) = (add(), add());

    assert!(first.is_ok(), "{first:?}");
    assert!(
        matches!(&second, Err(Error::DuplicateComponent { kind: k, .. }) if *k == kind),
        "{second:?}"
    );
}

#[tokio::test]
async fn a_builder_duplicate_under_the_error_policy_stops_serving() {
    let mcp = FastMCP::new("s")
        .on_duplicate(OnDuplicate::Error)
        .tool(echo("x"))
        .tool(echo("x"));

    let error = Client::connect(&mcp).await.unwrap_err();

    assert!(
        error
            .to_string()
            .contains("a tool named x is already registered"),
        "{error}"
    );
}

#[tokio::test]
async fn a_list_through_the_parent_sees_every_page_of_merged_components() {
    let parent = FastMCP::new("parent")
        .list_page_size(1)
        .tool(echo("a"))
        .mount(&FastMCP::new("child").tool(echo("b")).tool(echo("c")), None);
    let client = connect(&parent).await;

    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let names: Vec<Value> = tools.iter().map(|tool| json!(tool.name)).collect();
    assert_eq!(names, [json!("a"), json!("b"), json!("c")]);
}

#[derive(serde::Deserialize, schemars::JsonSchema)]
struct Confirm {
    confirmed: bool,
}

#[tokio::test]
async fn a_mounted_tool_that_asks_for_input_finishes_through_the_parent() {
    let delete = Tool::new("delete", |ctx: Context, _: JsonObject| async move {
        let rounds = ctx.request_state::<u32>().unwrap_or(0) + 1;
        ctx.set_request_state(&rounds)?;
        let answer = ctx.elicit::<Confirm>("confirm", "Delete?")?;
        let confirmed = matches!(answer, Elicitation::Accept(Confirm { confirmed: true }));
        Ok::<_, ToolError>(format!("{confirmed} after {rounds} rounds"))
    });
    let child = FastMCP::new("child")
        .request_state_key("a-child-key-that-is-at-least-32-bytes")
        .tool(delete);
    let parent = FastMCP::new("parent")
        .request_state_key("a-parent-key-that-is-at-least-32-bytes")
        .mount(&child, Some("c"));
    let builder = Client::builder().on_elicitation(|_| async {
        let mut result = protocol::ElicitResult::new(protocol::ElicitationAction::Accept);
        result.content = Some(json!({"confirmed": true}));
        result
    });
    let client = builder.connect(&parent).await.unwrap();

    let called = client.call_tool_raw("c_delete", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(text(&called), "true after 2 rounds");
}

/// A server whose tool, prompt, and resource each link to `data://cities`.
fn linking() -> FastMCP {
    let link = || ContentBlock::ResourceLink(protocol::Resource::new("data://cities", "cities"));
    FastMCP::new("child")
        .tool(Tool::new("link", move |_: Context, _: JsonObject| async move {
            fastmcp::tools::ToolResult::new([link()])
        }))
        .prompt(Prompt::new("link", move |_: Context, _: Arguments| async move {
            fastmcp::prompts::Message::new(protocol::Role::User, link())
        }))
}

#[tokio::test]
async fn resource_links_are_rewritten_into_the_namespace() {
    let parent = FastMCP::new("parent").mount(&linking(), Some("c"));
    let client = connect(&parent).await;

    let called = client.call_tool_raw("c_link", json!({})).await.unwrap();
    let rendered = client.get_prompt("c_link", json!({})).await.unwrap();
    client.close().await.unwrap();

    let uri_of = |block: &ContentBlock| block.as_resource_link().map(|link| link.uri.clone());
    assert_eq!(
        (
            uri_of(&called.content[0]),
            uri_of(&rendered.messages[0].content)
        ),
        (
            Some("data://c/cities".to_owned()),
            Some("data://c/cities".to_owned())
        )
    );
}

/// A server whose resource and prompt each ask to confirm before they answer.
fn asking() -> FastMCP {
    let resource = Resource::new("data://secret", |ctx: Context, _: Params| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Show it?")?;
        let confirmed = matches!(answer, Elicitation::Accept(Confirm { confirmed: true }));
        Ok::<_, fastmcp::resources::ResourceError>(format!("shown: {confirmed}"))
    })
    .unwrap();
    let prompt = Prompt::new("secret", |ctx: Context, _: Arguments| async move {
        let answer = ctx.elicit::<Confirm>("confirm", "Show it?")?;
        let confirmed = matches!(answer, Elicitation::Accept(Confirm { confirmed: true }));
        Ok::<_, fastmcp::prompts::PromptError>(format!("shown: {confirmed}"))
    });
    FastMCP::new("child").resource(resource).prompt(prompt)
}

#[tokio::test]
async fn a_namespaced_read_and_prompt_that_ask_for_input_finish() {
    let parent = FastMCP::new("parent").mount(&asking(), Some("c"));
    let builder = Client::builder().on_elicitation(|_| async {
        let mut result = protocol::ElicitResult::new(protocol::ElicitationAction::Accept);
        result.content = Some(json!({"confirmed": true}));
        result
    });
    let client = builder.connect(&parent).await.unwrap();

    let read = client.read_resource("data://c/secret").await.unwrap();
    let rendered = client.get_prompt("c_secret", json!({})).await.unwrap();
    client.close().await.unwrap();

    let prompt_text = rendered.messages[0]
        .content
        .as_text()
        .map(|text| text.text.clone());
    assert_eq!(
        (read_text(&read), prompt_text),
        (
            ("data://c/secret".to_owned(), "shown: true".to_owned()),
            Some("shown: true".to_owned())
        )
    );
}

#[rstest]
#[tokio::test]
async fn a_name_no_mounted_server_has_is_unknown_without_a_namespace(
    #[values(false, true)] child_masks: bool,
) {
    let child = FastMCP::new("child")
        .mount(&FastMCP::new("grandchild"), None)
        .mask_error_details(child_masks);
    let parent = FastMCP::new("parent").mount(&child, None);
    let client = connect(&parent).await;

    let read = client.read_resource("data://none").await.unwrap_err();
    let rendered = client.get_prompt("none", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert_eq!(
        (read.to_string(), rendered.to_string()),
        (
            "unknown resource: data://none (-32602)".to_owned(),
            "unknown prompt: none (-32602)".to_owned()
        )
    );
}

#[rstest]
#[case::warn(OnDuplicate::Warn, "second")]
#[case::ignore(OnDuplicate::Ignore, "first")]
#[case::replace(OnDuplicate::Replace, "second")]
#[tokio::test]
async fn the_duplicate_policy_applies_to_prompts_and_resources(
    #[case] policy: OnDuplicate,
    #[case] kept: &str,
) {
    let prompt =
        |text: &'static str| Prompt::new("p", move |_: Context, _: Arguments| async move { text });
    let resource = |text: &'static str| {
        Resource::new("data://r", move |_: Context, _: Params| async move { text }).unwrap()
    };
    let server = FastMCP::new("s")
        .on_duplicate(policy)
        .prompt(prompt("first"))
        .prompt(prompt("second"))
        .resource(resource("first"))
        .resource(resource("second"));
    let client = connect(&server).await;

    let rendered = client.get_prompt("p", json!({})).await.unwrap();
    let read = client.read_resource("data://r").await.unwrap();
    client.close().await.unwrap();

    let prompt_text = rendered.messages[0]
        .content
        .as_text()
        .map(|text| text.text.clone());
    assert_eq!(
        (prompt_text, read_text(&read).1),
        (Some(kept.to_owned()), kept.to_owned())
    );
}
