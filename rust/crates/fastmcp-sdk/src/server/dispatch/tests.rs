use std::sync::{Arc, OnceLock};

use rmcp::model::{ClientRequest, CustomRequest};
use serde_json::{Value, json};
use tokio::sync::mpsc;

use super::Operation;
use crate::{
    CancellationToken, Context, FastMCP, ProtocolError, RequestSnapshot, ServerHandle,
    client::{Client, ClientError},
    extension::{Method, ServerExtension},
    prompts::serve::ListPrompts,
    prompts::{Arguments, Message, Prompt},
    protocol::JsonObject,
    resources::{
        Params, Resource,
        serve::{ListResourceTemplates, ListResources},
    },
    store::{AnyStore, MemoryStore, Store, Ttl},
    tools::{Tool, serve::ListTools},
};

fn snapshot() -> RequestSnapshot {
    serde_json::from_value(json!({
        "requestId": 1,
        "method": "tools/list",
        "meta": {},
        "httpHeaders": null,
        "accessToken": null,
    }))
    .unwrap()
}

fn tool(name: &str, answer: &'static str) -> Tool {
    Tool::new(name, move |_: Context, _: JsonObject| async move { answer })
}

async fn note(_: Context, _: Params) -> &'static str {
    "note"
}

async fn hello(_: Context, _: Arguments) -> Vec<Message> {
    vec![Message::user("hi")]
}

/// Two of each kind of component, served one item to a page.
fn two_of_each() -> FastMCP {
    FastMCP::new("s")
        .list_page_size(1)
        .tool(tool("a", "a"))
        .tool(tool("b", "b"))
        .resource(Resource::new("n://1", note).unwrap())
        .resource(Resource::new("n://2", note).unwrap())
        .resource(Resource::new("t://{a}", note).unwrap())
        .resource(Resource::new("u://{a}", note).unwrap())
        .prompt(Prompt::new("p", hello))
        .prompt(Prompt::new("q", hello))
}

#[tokio::test]
async fn the_end_of_the_chain_answers_a_list_whole() {
    let mcp = two_of_each();
    let ctx = || Context::detached(&mcp.handle(), snapshot(), (), CancellationToken::new());

    let tools = ListTools(None).answer(ctx().unwrap()).await.unwrap();
    let resources = ListResources(None).answer(ctx().unwrap()).await.unwrap();
    let templates = ListResourceTemplates(None)
        .answer(ctx().unwrap())
        .await
        .unwrap();
    let prompts = ListPrompts(None).answer(ctx().unwrap()).await.unwrap();

    assert_eq!(
        (
            tools.tools.len(),
            resources.resources.len(),
            templates.resource_templates.len(),
            prompts.prompts.len()
        ),
        (2, 2, 2, 2)
    );
}

#[tokio::test]
async fn a_client_gets_a_list_one_page_at_a_time() {
    let client = Client::connect(&two_of_each()).await.unwrap();
    let service = client.connection().service();

    let tools = service.list_tools(None).await.unwrap();
    let resources = service.list_resources(None).await.unwrap();
    let templates = service.list_resource_templates(None).await.unwrap();
    let prompts = service.list_prompts(None).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            (tools.tools.len(), tools.next_cursor.is_some()),
            (resources.resources.len(), resources.next_cursor.is_some()),
            (
                templates.resource_templates.len(),
                templates.next_cursor.is_some()
            ),
            (prompts.prompts.len(), prompts.next_cursor.is_some())
        ),
        ((1, true), (1, true), (1, true), (1, true))
    );
}

#[tokio::test]
async fn a_list_names_the_component_a_call_reaches() {
    let mcp = FastMCP::new("s")
        .tool(tool("t", "first"))
        .tool(tool("t", "second"))
        .resource(Resource::new("n://{id}", |_: Context, _: Params| async { "template" }).unwrap())
        .resource(Resource::new("n://fixed", |_: Context, _: Params| async { "fixed" }).unwrap());
    let client = Client::connect(&mcp).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    let called = client.call_tool("t", json!({})).await.unwrap();
    let resources = client.list_resources().await.unwrap();
    let read = client.read_resource("n://fixed").await.unwrap();
    client.close().await.unwrap();

    let text = serde_json::to_value(&read.contents[0]).unwrap()["text"].clone();
    assert_eq!(
        (tools.len(), called.text(), resources.len(), text),
        (1, Some("second"), 1, json!("fixed"))
    );
}

/// Reports, each time the server calls it, whether the registry's lock was
/// free: an extension or a state value that reads or changes the server
/// from inside the call would deadlock otherwise.
struct Probe {
    server: Arc<OnceLock<ServerHandle>>,
    free: mpsc::UnboundedSender<(&'static str, bool)>,
}

impl Probe {
    fn report(&self, call: &'static str) {
        let server = self.server.get();
        let free = server.is_some_and(|s| s.shared.components.try_write().is_ok());
        self.free.send((call, free)).unwrap();
    }
}

impl Clone for Probe {
    fn clone(&self) -> Self {
        self.report("state");
        Self {
            server: Arc::clone(&self.server),
            free: self.free.clone(),
        }
    }
}

impl ServerExtension for Probe {
    fn identifier(&self) -> &'static str {
        "test.example/probe"
    }

    fn settings(&self) -> JsonObject {
        self.report("settings");
        JsonObject::new()
    }

    fn methods(&self) -> Vec<Method> {
        self.report("methods");
        vec![Method::new("probe/ping", |_: Context, _: Value| async {
            Ok::<_, ProtocolError>(())
        })]
    }
}

#[tokio::test]
async fn the_server_calls_user_code_without_holding_its_registry() {
    let (free, mut received) = mpsc::unbounded_channel();
    let server = Arc::new(OnceLock::new());
    let probe = || Probe {
        server: Arc::clone(&server),
        free: free.clone(),
    };
    let reads = Tool::new("reads", |ctx: Context, _: JsonObject| async move {
        ctx.state::<Probe>().is_some()
    });
    let mcp = FastMCP::new("s");
    server.set(mcp.handle()).unwrap();
    let mcp = mcp.extension(probe()).state(probe()).tool(reads);

    let client = Client::connect(&mcp).await.unwrap();
    let request = ClientRequest::CustomRequest(CustomRequest::new("probe/ping", None));
    let peer = client.connection().service().peer();
    peer.send_request(request).await.unwrap();
    client.call_tool("reads", json!({})).await.unwrap();
    client.close().await.unwrap();

    let calls: Vec<_> = std::iter::from_fn(|| received.try_recv().ok()).collect();
    let held: Vec<_> = calls.iter().filter(|(_, free)| !free).collect();
    let kinds: std::collections::BTreeSet<_> = calls.iter().map(|(call, _)| *call).collect();
    assert_eq!(held, Vec::<&(&str, bool)>::new());
    assert_eq!(kinds, ["methods", "settings", "state"].into());
}

#[rstest::rstest]
#[case::zero_turns_paging_off(0, None)]
#[case::one(1, Some("ImEi"))]
#[tokio::test]
async fn the_page_size_is_settled_when_the_server_is_built(
    #[case] size: usize,
    #[case] next: Option<&str>,
) {
    let mcp = FastMCP::new("s")
        .list_page_size(size)
        .tool(tool("a", "a"))
        .tool(tool("b", "b"));
    let client = Client::connect(&mcp).await.unwrap();

    let page = client.connection().service().list_tools(None).await;
    let bad = client
        .connection()
        .service()
        .list_tools(Some(
            crate::protocol::PaginatedRequestParams::default().with_cursor(Some("%".to_owned())),
        ))
        .await;
    client.close().await.unwrap();

    let page = page.unwrap();
    assert_eq!(
        (
            page.tools.len() + usize::from(next.is_some()),
            page.next_cursor.as_deref()
        ),
        (2, next)
    );
    assert!(bad.unwrap_err().to_string().contains("-32602"));
}

/// An extension whose `tools/call` interceptor panics.
struct PanicsInInterceptor;

impl ServerExtension for PanicsInInterceptor {
    fn identifier(&self) -> &'static str {
        "x.test/panics"
    }

    async fn intercept_tool_call(
        &self,
        _: crate::protocol::CallToolRequestParams,
        _: Context,
        _: crate::extension::ToolCallNext,
    ) -> Result<crate::protocol::CallToolResponse, crate::middleware::RequestError> {
        tokio::task::yield_now().await;
        panic!("the interceptor failed")
    }
}

#[rstest::rstest]
#[case::interceptor(FastMCP::new("s").tool(tool("t", "t")).extension(PanicsInInterceptor))]
#[case::span_hook(FastMCP::new("s").tool(tool("t", "t")).on_request_span(|_, ctx| assert_ne!(ctx.method(), "tools/call", "the hook failed")))]
#[tokio::test]
async fn a_panic_while_answering_is_an_internal_error(#[case] mcp: FastMCP) {
    let client = Client::connect(&mcp).await.unwrap();

    let called = client.call_tool("t", json!({})).await;
    client.close().await.unwrap();

    let message = called.unwrap_err().to_string();
    assert!(message.contains("-32603"), "{message}");
}

/// The builders refuse an unusable key once the server serves, so this
/// sets one past them, as nothing outside the crate can.
#[tokio::test]
async fn a_request_state_key_that_cannot_be_used_is_an_internal_error() {
    let mcp = FastMCP::new("s").tool(tool("t", "t"));
    let client = Client::connect(&mcp).await.unwrap();

    mcp.handle()
        .update(crate::server::changes::Changed::NONE, |components| {
            components.options.request_state_keys = Some((b"short".to_vec(), Vec::new()));
        });
    let called = client.call_tool("t", json!({})).await;
    client.close().await.unwrap();

    let message = called.unwrap_err().to_string();
    assert!(message.contains("-32603"), "{message}");
}

#[tokio::test]
async fn corrupt_visibility_rules_in_a_mount_fail_the_call_with_a_protocol_error() {
    let store = AnyStore::new(MemoryStore::new());
    let child = FastMCP::new("child")
        .tool(tool("read", "note"))
        .session_store(store.clone());
    let parent = FastMCP::new("parent").mount(&child, Some("notes"));
    let client = Client::connect(&parent).await.unwrap();
    store
        .put(
            "fastmcp_state",
            "process:_visibility_rules",
            JsonObject::from_iter([("value".into(), json!("private"))]),
            Ttl::Never,
        )
        .await
        .unwrap();

    let result = client.call_tool_raw("notes_read", json!({})).await;
    client.close().await.unwrap();

    assert!(matches!(
        result,
        Err(ClientError::Protocol(error))
            if error == ProtocolError::internal("Session storage unavailable.")
    ));
}

struct CheckRegistry {
    server: std::sync::Weak<crate::server::handle::Shared>,
    writable: mpsc::UnboundedSender<bool>,
}

impl crate::telemetry::Telemetry for CheckRegistry {
    fn failed(&self, _: &tracing::Span, _: &crate::telemetry::Failure) {
        let server = self.server.upgrade().unwrap();
        let writable = server.components.try_write().is_ok();
        self.writable.send(writable).unwrap();
    }
}

#[tokio::test]
async fn a_failed_mount_calls_telemetry_with_the_registry_unlocked() {
    let child =
        FastMCP::new("child").tool(Tool::new("broken", |_: Context, _: JsonObject| async {
            Err::<String, _>(crate::tools::ToolError::new("failed"))
        }));
    let parent = FastMCP::new("parent").mount(&child, None);
    let (writable, mut reports) = mpsc::unbounded_channel();
    let hook = CheckRegistry {
        server: Arc::downgrade(&parent.handle().shared),
        writable,
    };
    let client = Client::connect(&parent.telemetry(hook)).await.unwrap();

    let _ = client.call_tool("broken", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    let writable: Vec<_> = std::iter::from_fn(|| reports.try_recv().ok()).collect();
    assert_eq!(writable, [true, true, true]);
}
