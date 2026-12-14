use super::connect;
use fastmcp::{
    Context, FastMCP, protocol::JsonObject, providers::Provider, proxy::ProxyProvider,
    skills::Skill, tools::Tool,
};
use serde_json::json;
use std::time::Duration;
use tokio_util::sync::CancellationToken;

pub(super) fn context(method: &str, tenant: &str) -> Context {
    let snapshot = serde_json::from_value(json!({
        "requestId":7,
        "method":method,
        "meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","tenant":tenant},
    }))
    .unwrap();
    Context::detached(
        &FastMCP::new("gateway").handle(),
        snapshot,
        (),
        CancellationToken::new(),
    )
    .unwrap()
}

fn add(server: &FastMCP, name: &'static str) {
    server
        .handle()
        .add_tool(Tool::new(name, |_: Context, _: JsonObject| async { "ok" }))
        .unwrap();
}

#[tokio::test]
async fn lookups_use_only_the_same_callers_last_list() {
    let backend = FastMCP::new("dynamic");
    add(&backend, "one");
    let proxy = ProxyProvider::new(connect(&backend).await);
    let alice = context("tools/call", "alice");
    let bob = context("tools/call", "bob");
    assert_eq!(
        proxy
            .list_tools(&context("tools/list", "alice"))
            .await
            .unwrap()
            .len(),
        1
    );
    add(&backend, "two");
    assert!(proxy.get_tool("two", &alice).await.unwrap().is_none());
    assert!(proxy.get_tool("two", &bob).await.unwrap().is_some());
    add(&backend, "three");
    assert_eq!(
        proxy
            .list_tools(&context("tools/list", "bob"))
            .await
            .unwrap()
            .len(),
        3
    );
    add(&backend, "four");
    let uncached = proxy.cache_ttl(Duration::ZERO);
    assert!(uncached.get_tool("four", &bob).await.unwrap().is_some());
}

#[tokio::test]
async fn a_proxy_can_supply_the_servers_skill_catalog() {
    let skill = Skill::new("review", "Review a change", "Run tests").unwrap();
    let backend = FastMCP::new("team").skill(skill.clone());
    let proxy = ProxyProvider::new(connect(&backend).await);
    let gateway = FastMCP::new("gateway").skill_source(proxy);
    let client = connect(&gateway).await;
    let listed = client.list_skills().await.unwrap();
    assert_eq!(listed[0].uri, "skill://review/SKILL.md");
    assert_eq!(
        client.read_skill(&listed[0].uri).await.unwrap().files(),
        skill.files()
    );
    client.close().await.unwrap();
}

#[rstest::rstest]
#[case::direct(|p| FastMCP::new("gateway").add_provider(p, Some("east")))]
#[case::mounted(|p| FastMCP::new("gateway").mount(&FastMCP::new("mid").add_provider(p, None), Some("east")))]
#[case::wrapped(|p| FastMCP::new("gateway").add_provider(fastmcp::transforms::Transformed::new(p), Some("east")))]
#[tokio::test]
async fn a_backend_change_invalidates_the_cached_list_and_notifies_the_front(
    #[case] front: fn(ProxyProvider) -> FastMCP,
) {
    use tokio::{sync::mpsc::unbounded_channel, time::timeout};
    let backend = FastMCP::new("dynamic");
    add(&backend, "one");
    let proxy = ProxyProvider::new(connect(&backend).await);
    let gateway = front(proxy);
    let (send, mut received) = unbounded_channel();
    let client = fastmcp::client::Client::builder()
        .on_tool_list_changed(move || send.send(()).unwrap())
        .connect(&gateway)
        .await
        .unwrap();
    assert_eq!(client.list_tools().await.unwrap()[0].name, "east_one");
    add(&backend, "two");
    assert_eq!(
        timeout(Duration::from_secs(2), received.recv())
            .await
            .unwrap(),
        Some(())
    );
    assert_eq!(
        client
            .call_tool("east_two", json!({}))
            .await
            .unwrap()
            .text(),
        Some("ok")
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_hidden_change_stays_private_and_later_visible_changes_still_arrive() {
    use fastmcp::{
        auth::{AuthMiddleware, restrict_tag},
        client::Client,
        prompts::{Arguments, Prompt},
        resources::{Params, Resource},
    };
    use tokio::{sync::mpsc::unbounded_channel, time::timeout};
    let backend = super::backend();
    let gateway = fastmcp::create_proxy(connect(&backend).await)
        .middleware(AuthMiddleware::new(restrict_tag("admin", ["admin"])));
    let (tx, mut rx) = unbounded_channel();
    let tools = tx.clone();
    let prompts = tx.clone();
    let client = Client::builder()
        .on_tool_list_changed(move || tools.send("tools").unwrap())
        .on_prompt_list_changed(move || prompts.send("prompts").unwrap())
        .on_resource_list_changed(move || tx.send("resources").unwrap())
        .connect(&gateway)
        .await
        .unwrap();
    client.list_tools().await.unwrap();
    client.list_resources().await.unwrap();
    client.list_resource_templates().await.unwrap();
    client.list_prompts().await.unwrap();
    let handle = backend.handle();
    handle
        .add_tool(
            Tool::new("secret", |_: Context, _: JsonObject| async { "private" }).tags(["admin"]),
        )
        .unwrap();
    handle
        .add_prompt(Prompt::new("marker", |_: Context, _: Arguments| async {
            "ok"
        }))
        .unwrap();
    let limit = Duration::from_secs(2);
    assert_eq!(timeout(limit, rx.recv()).await.unwrap(), Some("prompts"));
    add(&backend, "two");
    assert_eq!(timeout(limit, rx.recv()).await.unwrap(), Some("tools"));
    handle
        .add_resource(Resource::new("demo://one", |_: Context, _: Params| async { "ok" }).unwrap())
        .unwrap();
    assert_eq!(timeout(limit, rx.recv()).await.unwrap(), Some("resources"));
    handle
        .add_resource(Resource::new("demo://{id}", |_: Context, _: Params| async { "ok" }).unwrap())
        .unwrap();
    assert_eq!(timeout(limit, rx.recv()).await.unwrap(), Some("resources"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn debug_keeps_private_lists_out_of_logs() {
    let backend = FastMCP::new("dynamic");
    add(&backend, "private_tool");
    let proxy = ProxyProvider::new(connect(&backend).await);
    let tools = proxy
        .list_tools(&context("tools/list", "alice"))
        .await
        .unwrap();
    assert_eq!(tools[0].name, "private_tool");
    assert!(!format!("{proxy:?}").contains("private_tool"));
}

#[tokio::test]
async fn task_admission_refuses_a_proxied_tool() {
    let proxy = ProxyProvider::new(connect(&super::backend()).await);
    let config = proxy
        .tool_task_config("forecast", &context("tools/call", "alice"))
        .await
        .unwrap();
    assert!(!config.supports_tasks());
}

#[tokio::test(start_paused = true)]
async fn a_hung_backend_cannot_block_the_merged_catalog() {
    struct Stalled;
    impl Provider for Stalled {
        async fn list_tools(
            &self,
            _: &Context,
        ) -> Result<Vec<fastmcp::protocol::Tool>, fastmcp::middleware::RequestError> {
            std::future::pending().await
        }
    }
    let backend = FastMCP::new("stall").add_provider(Stalled, None);
    let proxy = ProxyProvider::new(connect(&backend).await);
    let gateway = FastMCP::new("gateway").add_provider(proxy, None);
    add(&gateway, "local");
    let client = connect(&gateway).await;
    let tools = tokio::time::timeout(Duration::from_secs(31), client.list_tools())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(tools[0].name, "local");
    client.close().await.unwrap();
}

#[tokio::test(start_paused = true)]
async fn a_stalled_skill_file_does_not_block_the_local_catalog() {
    use fastmcp::{
        middleware::{Middleware, Next, RequestError},
        protocol::{ReadResourceRequestParams, ReadResourceResponse},
    };
    struct Stalled;
    impl Middleware for Stalled {
        async fn on_read_resource(
            &self,
            _: ReadResourceRequestParams,
            _: Context,
            _: Next<ReadResourceRequestParams, ReadResourceResponse>,
        ) -> Result<ReadResourceResponse, RequestError> {
            std::future::pending().await
        }
    }
    let skill = Skill::new("review", "Review a change", "Run tests").unwrap();
    let backend = FastMCP::new("stall").skill(skill).middleware(Stalled);
    let proxy = ProxyProvider::new(connect(&backend).await);
    let local = Skill::new("local", "Local skill", "Read docs").unwrap();
    let gateway = FastMCP::new("gateway").skill(local).skill_source(proxy);
    let client = connect(&gateway).await;
    let listed = tokio::time::timeout(Duration::from_secs(31), client.list_skills())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(listed[0].uri, "skill://local/SKILL.md");
    client.close().await.unwrap();
}
