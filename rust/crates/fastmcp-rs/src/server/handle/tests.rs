use std::sync::mpsc;

use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

use crate::{
    Context, Error, FastMCP,
    client::Client,
    extension::ServerExtension,
    prompts::{Arguments, Message, Prompt},
    protocol::JsonObject,
    resources::{Params, Resource},
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: Empty| async { "called" })
}

#[tokio::test]
async fn a_tool_added_through_the_handle_after_serving_is_listed_and_called() {
    let mcp = FastMCP::new("s").tool(tool("before"));
    let client = Client::connect(&mcp).await.unwrap();

    mcp.handle().add_tool(tool("after")).unwrap();
    let listed = client.list_tools().await.unwrap();
    let called = client.call_tool("after", json!({})).await.unwrap();
    client.close().await.unwrap();

    let names: Vec<&str> = listed.iter().map(|tool| &*tool.name).collect();
    assert_eq!(
        (names, called.text()),
        (vec!["after", "before"], Some("called"))
    );
}

#[tokio::test]
async fn a_resource_and_a_prompt_added_through_the_handle_are_served() {
    let mcp = FastMCP::new("s");
    let client = Client::connect(&mcp).await.unwrap();
    let resource = Resource::new("a://b", |_: Context, _: Params| async { "text" }).unwrap();
    let prompt = Prompt::new("p", |_: Context, _: Arguments| async {
        vec![Message::user("hi")]
    });

    mcp.handle().add_resource(resource).unwrap();
    mcp.handle().add_prompt(prompt).unwrap();
    let resources = client.list_resources().await.unwrap();
    let prompts = client.list_prompts().await.unwrap();
    let read = client.read_resource("a://b").await.unwrap();
    let got = client.get_prompt("p", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            resources.len(),
            prompts.len(),
            read.contents.len(),
            got.messages.len()
        ),
        (1, 1, 1, 1)
    );
}

#[derive(Deserialize, JsonSchema)]
struct BadHeader {
    #[schemars(extend("x-mcp-header" = "Bad Name"))]
    _region: String,
}

#[test]
fn a_tool_with_an_invalid_header_is_refused() {
    let invalid = Tool::new("t", |_: Context, _: BadHeader| async {});

    let added = FastMCP::new("s").handle().add_tool(invalid);

    assert!(matches!(added, Err(Error::InvalidTool { .. })), "{added:?}");
}

#[rstest::rstest]
#[case::tool(|handle: &crate::ServerHandle| handle.add_tool(tool("t").requires_state::<u8>()))]
#[case::resource(|handle: &crate::ServerHandle| handle.add_resource(Resource::new("a://b", |_: Context, _: Params| async { "" }).unwrap().requires_state::<u8>()))]
#[case::prompt(|handle: &crate::ServerHandle| handle.add_prompt(Prompt::new("p", |_: Context, _: Arguments| async { vec![Message::user("")] }).requires_state::<u8>()))]
fn a_component_that_needs_missing_state_is_refused(
    #[case] add: fn(&crate::ServerHandle) -> Result<(), Error>,
) {
    let handle = FastMCP::new("s").handle();

    let added = add(&handle);

    assert!(
        matches!(added, Err(Error::MissingState { .. })),
        "{added:?}"
    );
}

#[test]
fn a_component_whose_state_is_registered_is_added() {
    let handle = FastMCP::new("s").state(7_u8).handle();
    let reads = Tool::new("t", |_: Context, _: Empty| async {}).requires_state::<u8>();

    assert!(handle.add_tool(reads).is_ok());
}

#[test]
fn the_handle_names_the_server() {
    assert_eq!(FastMCP::new("named").handle().name(), "named");
}

/// An extension whose first `settings` call waits for the test, so that
/// the test can change the server while `info` is being computed.
struct PausesInSettings {
    paused: std::sync::Mutex<Option<(mpsc::Sender<()>, mpsc::Receiver<()>)>>,
}

impl ServerExtension for PausesInSettings {
    fn identifier(&self) -> &'static str {
        "x.test/pauses"
    }

    fn settings(&self) -> JsonObject {
        let paused = self.paused.lock().unwrap().take();
        if let Some((reached, resume)) = paused {
            reached.send(()).unwrap();
            resume.recv().unwrap();
        }
        JsonObject::new()
    }
}

struct Later;

impl ServerExtension for Later {
    fn identifier(&self) -> &'static str {
        "x.test/later"
    }
}

#[test]
fn a_change_made_while_the_info_is_computed_is_in_the_next_info() {
    let (reached, paused) = mpsc::channel();
    let (resume, resumed) = mpsc::channel();
    let mcp = FastMCP::new("s").extension(PausesInSettings {
        paused: std::sync::Mutex::new(Some((reached, resumed))),
    });
    let handle = mcp.handle();
    let reader = std::thread::spawn({
        let handle = handle.clone();
        move || drop(handle.info())
    });

    paused.recv().unwrap();
    let _ = mcp.clone().extension(Later);
    resume.send(()).unwrap();
    reader.join().unwrap();
    let info = handle.info();

    let extensions = info.capabilities.extensions.clone().unwrap_or_default();
    assert!(extensions.contains_key("x.test/later"), "{extensions:?}");
}

#[derive(Clone)]
struct Missing;

#[rstest::rstest]
#[case::tool(|mcp: FastMCP| mcp.tool(tool("t").requires_state::<Missing>()))]
#[case::tool_header(|mcp: FastMCP| mcp.tool(Tool::new("t", |_: Context, _: BadHeader| async {})))]
#[case::resource(|mcp: FastMCP| mcp.resource(Resource::new("a://b", |_: Context, _: Params| async { "" }).unwrap().requires_state::<Missing>()))]
#[case::prompt(|mcp: FastMCP| mcp.prompt(Prompt::new("p", |_: Context, _: Arguments| async { vec![Message::user("")] }).requires_state::<Missing>()))]
#[case::request_state_key(|mcp: FastMCP| mcp.request_state_key("short"))]
#[case::extension(|mcp: FastMCP| mcp.extension(Later))]
#[tokio::test]
async fn a_builder_on_a_serving_server_refuses_what_serving_would(
    #[case] build: fn(FastMCP) -> FastMCP,
) {
    let mcp = FastMCP::new("s");
    let client = Client::connect(&mcp).await.unwrap();
    let before = format!("{mcp:?}");

    let logged = {
        let (logs, _guard) = crate::server::logs::Logs::capture();
        let _ = build(mcp.clone());
        logs.messages()
    };
    client.close().await.unwrap();

    assert_eq!(
        (format!("{mcp:?}"), logged.len()),
        (before, 1),
        "{logged:?}"
    );
}

#[tokio::test]
async fn a_builder_on_a_serving_server_adds_what_passes_the_checks() {
    let mcp = FastMCP::new("s");
    let client = Client::connect(&mcp).await.unwrap();

    let _ = mcp.clone().tool(tool("late"));
    let listed = client.list_tools().await.unwrap();
    client.close().await.unwrap();

    assert_eq!(listed.len(), 1);
}

#[tokio::test]
async fn a_replaced_template_keeps_its_place_among_the_matches() {
    let template = |uri: &str, text: &'static str| {
        Resource::new(uri, move |_: Context, _: Params| async move { text }).unwrap()
    };
    let mcp = FastMCP::new("s")
        .resource(template("t://{id}", "first"))
        .resource(template("t://{path*}", "second"));
    let client = Client::connect(&mcp).await.unwrap();

    mcp.handle()
        .add_resource(template("t://{id}", "replaced"))
        .unwrap();
    let read = client.read_resource("t://x").await.unwrap();
    client.close().await.unwrap();

    let text = serde_json::to_value(&read.contents[0]).unwrap()["text"].clone();
    assert_eq!(text, json!("replaced"));
}
