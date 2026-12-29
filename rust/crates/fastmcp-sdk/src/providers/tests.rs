#![expect(
    clippy::unused_async_trait_impl,
    reason = "the test providers answer at once, without awaiting"
)]

use rstest::rstest;
use serde_json::json;
use tokio_util::sync::CancellationToken;

use super::{Provider, namespace};
use crate::{
    Context, Error, FastMCP, RequestSnapshot,
    extension::StartError,
    middleware::{Middleware, Next, RequestError},
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, JsonObject,
        ReadResourceRequestParams,
    },
    tools::Tool,
};

fn snapshot(headers: Option<&[(&str, &str)]>) -> RequestSnapshot {
    serde_json::from_value(json!({
        "requestId": 1,
        "method": "tools/call",
        "meta": {},
        "httpHeaders": headers,
        "accessToken": null,
    }))
    .unwrap()
}

fn detached(server: &FastMCP, headers: Option<&[(&str, &str)]>) -> Context {
    let token = CancellationToken::new();
    Context::detached(&server.handle(), snapshot(headers), (), token).unwrap()
}

/// A provider that serves every name and URI, so that only the namespace
/// decides what reaches it.
struct Everything;

impl Provider for Everything {
    async fn call_tool(
        &self,
        _: CallToolRequestParams,
        _: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        Err(RequestError::new("reached"))
    }

    async fn read_resource(
        &self,
        _: ReadResourceRequestParams,
        _: Context,
    ) -> Result<Option<crate::protocol::ReadResourceResponse>, RequestError> {
        Err(RequestError::new("reached"))
    }

    async fn render_prompt(
        &self,
        _: GetPromptRequestParams,
        _: Context,
    ) -> Result<Option<crate::protocol::GetPromptResponse>, RequestError> {
        Err(RequestError::new("reached"))
    }
}

#[tokio::test]
async fn a_namespace_passes_on_only_what_is_in_it() {
    let provider = namespace::wrap(std::sync::Arc::new(Everything), Some("ns"));
    let ctx = detached(&FastMCP::new("s"), None);

    let outside = (
        provider
            .call_tool(CallToolRequestParams::new("x"), ctx.clone())
            .await
            .is_ok_and(|served| served.is_none()),
        provider
            .read_resource(ReadResourceRequestParams::new("data://x"), ctx.clone())
            .await
            .is_ok_and(|served| served.is_none()),
        provider
            .render_prompt(GetPromptRequestParams::new("x"), ctx.clone())
            .await
            .is_ok_and(|served| served.is_none()),
    );
    let inside = provider
        .call_tool(CallToolRequestParams::new("ns_x"), ctx)
        .await;

    assert_eq!(outside, (true, true, true));
    assert_eq!(
        inside.err().map(|error| error.to_string()),
        Some("reached".to_owned())
    );
}

/// A provider that cannot start.
struct Broken;

impl Provider for Broken {
    async fn start(&self) -> Result<(), StartError> {
        Err("no upstream".into())
    }
}

#[rstest]
#[case::provider(false, "provider fastmcp::providers::tests::Broken")]
#[case::mount(true, "mounted server child")]
#[tokio::test]
async fn a_start_failure_names_the_provider(#[case] mounted: bool, #[case] identifier: &str) {
    let parent = if mounted {
        let child = FastMCP::new("child").add_provider(Broken, None);
        FastMCP::new("parent").mount(&child, None)
    } else {
        FastMCP::new("parent").add_provider(Broken, None)
    };

    let error = parent.start().await.unwrap_err();

    assert!(
        matches!(&error, Error::ExtensionStart { identifier: id, .. } if id == identifier),
        "{error}"
    );
}

#[tokio::test]
async fn a_tool_without_a_provider_is_unknown() {
    let mcp = FastMCP::new("s").add_provider(Everything, Some("ns"));
    let ctx = detached(&mcp, None);

    let called = mcp
        .handle()
        .call_tool(CallToolRequestParams::new("missing"), ctx)
        .await;

    assert_eq!(
        called.err().map(|error| error.to_string()),
        Some("unknown tool: missing (-32602)".to_owned())
    );
}

#[test]
fn providers_name_their_types_in_debug_output() {
    let mcp = FastMCP::new("s").add_provider(Everything, None);

    let debug = format!("{:?}", mcp.handle().providers());

    assert_eq!(debug, r#"["fastmcp::providers::tests::Everything"]"#);
}

#[tokio::test]
async fn a_change_below_reaches_every_server_above() {
    let leaf = FastMCP::new("leaf");
    let middle = FastMCP::new("middle").mount(&leaf, None);
    let top = FastMCP::new("top").mount(&middle, None);
    let mut changes = top.handle().subscribe();

    leaf.handle().notify_prompts_changed();

    assert_eq!(
        changes.recv().await.map(|changed| changed.prompts),
        Some(true)
    );
}

#[test]
fn a_dropped_parent_ends_its_relay() {
    let child = FastMCP::new("child");
    drop(FastMCP::new("parent").mount(&child, None));
    let mut changes = child.handle().subscribe();

    child.handle().notify_tools_changed();

    assert_eq!(changes.try_recv().map(|changed| changed.tools), Some(true));
}

/// `top`, which reaches `leaf` through two servers that both mount it.
fn diamond(leaf: &FastMCP) -> FastMCP {
    let left = FastMCP::new("left").mount(leaf, Some("l"));
    let right = FastMCP::new("right").mount(leaf, Some("r"));
    FastMCP::new("top").mount(&left, None).mount(&right, None)
}

/// `top`, which mounts `leaf` twice.
fn twice(leaf: &FastMCP) -> FastMCP {
    FastMCP::new("top")
        .mount(leaf, Some("a"))
        .mount(leaf, Some("b"))
}

#[rstest]
#[case::diamond(diamond)]
#[case::twice(twice)]
#[tokio::test]
async fn a_change_that_reaches_a_server_by_two_paths_is_announced_once(
    #[case] compose: fn(&FastMCP) -> FastMCP,
) {
    let leaf = FastMCP::new("leaf");
    let top = compose(&leaf);
    let mut changes = top.handle().subscribe();

    leaf.handle().notify_tools_changed();

    assert_eq!(
        (changes.recv().await, changes.try_recv()),
        (Some(crate::server::changes::Changed::TOOLS), None)
    );
}

#[test]
fn a_change_leaves_no_relay_to_a_dropped_parent() {
    let child = FastMCP::new("child");
    for _ in 0..3 {
        drop(FastMCP::new("parent").mount(&child, None));
    }

    child.handle().notify_tools_changed();

    assert_eq!(child.handle().shared.changes.relays(), 0);
}

#[tokio::test]
async fn a_lookup_finds_a_tool_of_a_grandchilds_provider() {
    let provider_tool = || {
        let schema = json!({"type": "object"}).as_object().cloned().unwrap();
        crate::protocol::Tool::new("deep", "", std::sync::Arc::new(schema))
    };
    let lister = Listing(provider_tool());
    let child = FastMCP::new("child").add_provider(lister, None);
    let parent = FastMCP::new("parent").mount(&child, None);
    let ctx = detached(&parent, None);

    let called = parent
        .handle()
        .call_tool(CallToolRequestParams::new("deep"), ctx)
        .await;

    assert_eq!(
        called.err().map(|error| error.to_string()),
        Some("listed but not callable".to_owned())
    );
}

/// A provider that lists one tool and fails every call of it.
struct Listing(crate::protocol::Tool);

impl Provider for Listing {
    async fn list_tools(&self, _: &Context) -> Result<Vec<crate::protocol::Tool>, RequestError> {
        Ok(vec![self.0.clone()])
    }

    async fn call_tool(
        &self,
        _: CallToolRequestParams,
        _: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        Err(RequestError::new("listed but not callable"))
    }
}

#[test]
fn the_entry_name_of_a_plain_provider_is_its_type() {
    let mcp = FastMCP::new("s").add_provider(
        Listing(crate::protocol::Tool::new(
            "x",
            "",
            std::sync::Arc::new(JsonObject::new()),
        )),
        None,
    );

    let names: Vec<_> = mcp
        .handle()
        .providers()
        .list()
        .iter()
        .map(|entry| entry.name().to_owned())
        .collect();

    assert_eq!(names, ["fastmcp::providers::tests::Listing"]);
}

#[test]
fn the_builder_logs_a_mount_that_loops_and_leaves_it_out() {
    let (logs, _guard) = crate::server::logs::Logs::capture();
    let parent = FastMCP::new("parent");

    let parent = parent.clone().mount(&parent, None);

    assert_eq!(
        (logs.messages(), parent.handle().providers().is_empty()),
        (vec!["the mount was refused".to_owned()], true)
    );
}

/// A provider that implements none of the methods, so it serves nothing.
struct Nothing;

impl Provider for Nothing {}

#[tokio::test]
async fn a_provider_that_implements_nothing_serves_nothing() {
    let mcp = FastMCP::new("s").add_provider(Nothing, None);
    let client = crate::client::Client::connect(&mcp).await.unwrap();

    let listed = (
        client.list_tools().await.unwrap().len(),
        client.list_resources().await.unwrap().len(),
        client.list_resource_templates().await.unwrap().len(),
        client.list_prompts().await.unwrap().len(),
    );
    let called = client.call_tool_raw("t", json!({})).await.is_err();
    let read = client.read_resource("data://r").await.is_err();
    let rendered = client.get_prompt("p", json!({})).await.is_err();
    client.close().await.unwrap();

    assert_eq!(
        (listed, called, read, rendered),
        ((0, 0, 0, 0), true, true, true)
    );
}

/// A provider that lists one tool and leaves calls to the default, which
/// serves none.
struct ListsOnly;

impl Provider for ListsOnly {
    async fn list_tools(&self, _: &Context) -> Result<Vec<crate::protocol::Tool>, RequestError> {
        let schema = std::sync::Arc::new(JsonObject::new());
        Ok(vec![crate::protocol::Tool::new("listed", "", schema)])
    }
}

#[tokio::test]
async fn a_tool_a_provider_lists_but_does_not_call_is_unknown() {
    let mcp = FastMCP::new("s").add_provider(ListsOnly, None);
    let ctx = detached(&mcp, None);

    let called = mcp
        .handle()
        .call_tool(CallToolRequestParams::new("listed"), ctx)
        .await;

    assert_eq!(
        called.err().map(|error| error.to_string()),
        Some("unknown tool: listed (-32602)".to_owned())
    );
}

#[rstest]
#[case::child_masks(true)]
#[case::child_shows(false)]
#[tokio::test]
async fn a_name_no_mounted_provider_has_is_unknown(#[case] child_masks: bool) {
    let child = FastMCP::new("child")
        .add_provider(Nothing, None)
        .mask_error_details(child_masks);
    let parent = FastMCP::new("parent").mount(&child, None);
    let handle = parent.handle();

    let called = handle
        .call_tool(CallToolRequestParams::new("t"), detached(&parent, None))
        .await;
    let read = crate::middleware::run(
        &handle,
        crate::resources::serve::ReadResource(ReadResourceRequestParams::new("data://r")),
        detached(&parent, None),
    )
    .await;

    assert_eq!(
        (
            called.err().map(|error| error.to_string()),
            read.err().map(|error| error.to_string())
        ),
        (
            Some("unknown tool: t (-32602)".to_owned()),
            Some("unknown resource: data://r (-32002)".to_owned())
        )
    );
}

#[tokio::test]
async fn a_mounted_call_runs_in_a_delegate_span() {
    let (logs, _guard) = crate::server::logs::Logs::capture();
    let child = FastMCP::new("child").tool(Tool::new("t", |_: Context, _: JsonObject| async {
        tracing::info!("inside");
    }));
    let parent = FastMCP::new("parent").mount(&child, None);
    let ctx = detached(&parent, None);

    let called = parent
        .handle()
        .call_tool(CallToolRequestParams::new("t"), ctx)
        .await;

    assert_eq!(
        (called.is_ok(), logs.messages()),
        (true, vec!["inside".to_owned()])
    );
}

/// A provider whose reads return contents at one URI, whatever URI was read.
struct AnswersAt(&'static str);

impl Provider for AnswersAt {
    async fn read_resource(
        &self,
        _: ReadResourceRequestParams,
        _: Context,
    ) -> Result<Option<crate::protocol::ReadResourceResponse>, RequestError> {
        let contents = crate::protocol::ResourceContents::text("text", self.0);
        let result = crate::protocol::ReadResourceResult::new(vec![contents]);
        Ok(Some(result.into()))
    }
}

/// The URI of the first contents in a complete read, or an empty string.
fn first_uri(read: Result<Option<crate::protocol::ReadResourceResponse>, RequestError>) -> String {
    let Ok(Some(crate::protocol::ReadResourceResponse::Complete(result))) = read else {
        return String::new();
    };
    match &result.contents[0] {
        crate::protocol::ResourceContents::TextResourceContents { uri, .. } => uri.clone(),
        _ => String::new(),
    }
}

#[rstest]
#[case::the_uri_read("mem://kept", "mem://ns/kept")]
#[case::another_uri("mem://other", "mem://other")]
#[tokio::test]
async fn a_namespace_renames_only_contents_at_the_uri_read(
    #[case] answered: &'static str,
    #[case] returned: &str,
) {
    let provider = namespace::wrap(std::sync::Arc::new(AnswersAt(answered)), Some("ns"));
    let ctx = detached(&FastMCP::new("s"), None);

    let read = provider
        .read_resource(ReadResourceRequestParams::new("mem://ns/kept"), ctx)
        .await;

    assert_eq!(first_uri(read), returned);
}

#[test]
fn a_change_bus_names_itself_in_debug_output() {
    let bus = crate::server::changes::ChangeBus::default();

    assert_eq!(format!("{bus:?}"), "ChangeBus { .. }");
}

/// Refuses every call with the error it makes.
struct Closed(fn() -> RequestError);

impl Middleware for Closed {
    async fn on_call_tool(
        &self,
        _: CallToolRequestParams,
        _: Context,
        _: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        Err((self.0)())
    }
}

#[rstest]
#[case::message(|| RequestError::new("closed"), "closed")]
#[case::protocol(
    || RequestError::protocol(crate::ProtocolError::invalid_params("closed")),
    "closed (-32602)"
)]
#[tokio::test]
async fn a_child_that_masks_passes_its_middlewares_refusal_through(
    #[case] refusal: fn() -> RequestError,
    #[case] expected: &str,
) {
    let tool = Tool::new("t", |_: Context, _: JsonObject| async { "ran" });
    let child = FastMCP::new("child")
        .tool(tool)
        .middleware(Closed(refusal))
        .mask_error_details(true);
    let mcp = FastMCP::new("parent").mount(&child, None);
    let ctx = detached(&mcp, None);

    let called = mcp
        .handle()
        .call_tool(CallToolRequestParams::new("t"), ctx)
        .await;

    assert_eq!(
        called.err().map(|error| error.to_string()),
        Some(expected.to_owned())
    );
}

#[tokio::test]
async fn an_in_process_call_refuses_a_mounted_tool_the_callers_auth_middleware_denies() {
    let tool = Tool::new("t", |_: Context, _: JsonObject| async { "ran" });
    let checks = crate::auth::require_scopes(["admin"]);
    let mcp = FastMCP::new("parent")
        .middleware(crate::auth::AuthMiddleware::new(checks))
        .mount(&FastMCP::new("child").tool(tool), None);
    let ctx = detached(&mcp, None);
    let reader = crate::AccessToken::new("reader", "client", ["read".to_owned()]);
    let access = crate::auth::Access::new(Some(reader), false);

    let server = mcp.handle();

    let call = server.call_tool(CallToolRequestParams::new("t"), ctx);
    let called = crate::auth::with_caller(access, call).await;

    assert_eq!(
        called.err().map(|error| error.to_string()),
        Some("unknown tool: t (-32602)".to_owned())
    );
}

fn deploy() -> Tool {
    Tool::new("deploy", |_: Context, _: JsonObject| async { "deployed" })
}

fn admin(server: &FastMCP) -> Context {
    let mut request = snapshot(None);
    request.access_token = Some(crate::AccessToken::new(
        "admin",
        "client",
        ["admin".to_owned()],
    ));
    Context::detached(&server.handle(), request, (), CancellationToken::new()).unwrap()
}

#[rstest]
#[case::local(FastMCP::new("s").tool(deploy().task(true)))]
#[case::mounted(FastMCP::new("s").mount(&FastMCP::new("child").tool(deploy().task(true)), None))]
#[tokio::test]
async fn task_lookup_and_execution_enforce_the_servers_auth_middleware(#[case] server: FastMCP) {
    let checks = crate::auth::require_scopes(["admin"]);
    let server = server.middleware(crate::auth::AuthMiddleware::new(checks));
    let handle = server.handle();
    let admin = admin(&server);
    let anonymous = detached(&server, None);
    let params = CallToolRequestParams::new("deploy");

    let found = handle.find_tool("deploy", &admin).await.unwrap();
    let allowed = handle
        .answer_task_call(params.clone(), admin)
        .await
        .unwrap();
    let hidden = handle.find_tool("deploy", &anonymous).await;
    let missing = handle.find_tool("missing", &anonymous).await;
    let denied = handle
        .answer_task_call(params, anonymous)
        .await
        .unwrap_err();

    assert!(found.task.supports_tasks());
    let CallToolResponse::Complete(result) = allowed else {
        panic!("input requested")
    };
    assert_eq!(result.content[0].as_text().unwrap().text, "deployed");
    assert!(hidden.is_none());
    assert!(missing.is_none());
    assert_eq!(denied.message(), "unknown tool: deploy");
}

#[rstest]
#[case::local(FastMCP::new("s").tool(deploy()))]
#[case::mounted(FastMCP::new("s").mount(&FastMCP::new("child").tool(deploy()), None))]
#[tokio::test]
async fn a_worker_cannot_run_a_direct_only_tool(#[case] server: FastMCP) {
    let params = CallToolRequestParams::new("deploy");
    let ctx = detached(&server, None);

    let denied = server
        .handle()
        .answer_task_call(params, ctx)
        .await
        .unwrap_err();

    assert_eq!(denied.message(), "unknown tool: deploy");
}
