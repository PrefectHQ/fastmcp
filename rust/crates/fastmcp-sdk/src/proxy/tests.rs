//! Cases a well-behaved server cannot send over a live connection.

use super::{
    ProxyProvider, forward,
    lists::{Cache, List},
    p,
    relay::Relay,
};
use crate::{
    Context, FastMCP,
    client::{
        Client,
        probe::{self, Listen, Probe},
    },
    context::RequestSnapshot,
    providers::Provider,
    skills::SkillSource,
};
use tokio_util::sync::CancellationToken;

pub(super) fn context() -> Context {
    let request = RequestSnapshot {
        method: "tools/list".to_owned(),
        request_id: p::RequestId::Number(1),
        meta: p::RequestMetaObject::new(),
        http_headers: None,
        access_token: None,
        transport: None,
    };
    Context::detached(
        &FastMCP::new("gateway").handle(),
        request,
        (),
        CancellationToken::new(),
    )
    .unwrap()
}

#[cfg(feature = "http-client")]
#[test]
fn http_tool_headers_require_the_schema_on_the_callers_connection() {
    let annotated = p::Tool::new(
        "regional",
        "weather",
        serde_json::from_value::<p::JsonObject>(serde_json::json!({
            "properties":{"region":{"type":"string","x-mcp-header":"Region"}}
        }))
        .unwrap(),
    );
    let plain = p::Tool::new("local", "weather", p::JsonObject::new());
    assert!(annotated.requires_schema());
    assert!(!plain.requires_schema());
}

#[test]
fn a_response_to_a_different_method_is_refused() {
    let ctx = context();
    let empty = p::ServerResult::empty(());
    assert!(p::Tool::unpack(empty.clone()).is_err());
    assert!(forward::call(&ctx, empty.clone()).is_err());
    assert!(forward::read(&ctx, empty.clone()).is_err());
    assert!(forward::render(&ctx, empty).is_err());
}

#[test]
fn response_metadata_keeps_extension_keys() {
    let mut blank = Some(p::MetaObject::default());
    forward::clean(&mut blank);
    assert_eq!(blank, None);
    let mut meta = p::MetaObject::default();
    meta.insert(
        "io.modelcontextprotocol/serverInfo".into(),
        "private".into(),
    );
    meta.insert("tenant".into(), "acme".into());
    let mut result = Some(meta);
    forward::clean(&mut result);
    assert_eq!(
        serde_json::json!(result),
        serde_json::json!({"tenant":"acme"})
    );
}

#[tokio::test]
#[expect(deprecated, reason = "logging remains supported for 2026-07-28")]
async fn a_lagging_or_closed_relay_does_not_block_the_client() {
    let ctx = context();
    let relay = Relay::default();
    let mut events = relay.listen();
    let token = p::ProgressToken(p::NumberOrString::Number(1));
    let notification = p::ProgressNotificationParam::new(token.clone(), 1.);
    for _ in 0..65 {
        relay.progress(&notification);
    }
    relay.progress(&p::ProgressNotificationParam::new(
        p::ProgressToken(p::NumberOrString::Number(2)),
        1.,
    ));
    relay.log(&p::LoggingMessageNotificationParam::new(
        p::LoggingLevel::Info,
        serde_json::json!("working"),
    ));
    drop(relay);
    tokio::time::timeout(
        std::time::Duration::from_secs(1),
        events.relay(&ctx, &token),
    )
    .await
    .unwrap();
}

#[tokio::test]
async fn a_failed_skill_listing_is_a_load_error() {
    let proxy = ProxyProvider::new(std::process::Command::new("nonexistent-fastmcp-program"));
    assert!(proxy.skills(context()).await.is_err());
}

#[tokio::test]
async fn a_backend_without_changes_can_still_serve_requests() {
    let (client, server) = probe::connect(Probe::tools_only(), Client::builder()).await;
    let proxy = ProxyProvider::new(client.unwrap());
    let gateway = FastMCP::new("front").add_provider(proxy.clone(), None);
    let ctx = context();
    let request = p::CallToolRequestParams::new("meta");
    assert!(proxy.call_tool(request, ctx).await.is_ok());
    drop((gateway, proxy));
    server.await.unwrap();
}

#[tokio::test]
async fn a_refused_change_stream_does_not_disable_forwarding() {
    let remote = Probe::announcing_changes().listening(Listen::Unimplemented);
    let (client, server) = probe::connect(remote, Client::builder()).await;
    let proxy = ProxyProvider::new(client.unwrap());
    let gateway = FastMCP::new("front").add_provider(proxy.clone(), None);
    assert!(
        proxy
            .call_tool(p::CallToolRequestParams::new("meta"), context())
            .await
            .is_ok()
    );
    drop((gateway, proxy));
    server.await.unwrap();
}

#[tokio::test]
async fn listing_limits_reject_oversized_catalogs_instead_of_truncating() {
    use crate::tools::Tool;
    let backend = FastMCP::new("pages")
        .list_page_size(1)
        .tool(Tool::new("a", |_: Context, _: p::JsonObject| async { "a" }))
        .tool(Tool::new("b", |_: Context, _: p::JsonObject| async { "b" }));
    let client = Client::connect(&backend).await.unwrap();
    assert!(Cache::<p::Tool>::pages(&client, None, 1, 10).await.is_err());
    assert!(Cache::<p::Tool>::pages(&client, None, 2, 1).await.is_err());
    assert_eq!(
        Cache::<p::Tool>::pages(&client, None, 2, 2)
            .await
            .unwrap()
            .len(),
        2
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_in_flight_list_cannot_refill_an_invalidated_cache() {
    use crate::middleware::RequestError;
    use std::sync::Arc;
    use tokio::sync::Notify;
    struct Held(Arc<Notify>, Arc<Notify>);
    impl Provider for Held {
        async fn list_tools(&self, _: &Context) -> Result<Vec<p::Tool>, RequestError> {
            self.0.notify_one();
            self.1.notified().await;
            Ok(Vec::new())
        }
    }
    let started = Arc::new(Notify::new());
    let resume = Arc::new(Notify::new());
    let held = Held(started.clone(), resume.clone());
    let backend = FastMCP::new("held").add_provider(held, None);
    let proxy = ProxyProvider::new(Client::connect(&backend).await.unwrap());
    let ctx = context();
    let invalidate = async {
        started.notified().await;
        proxy.inner.lists.tools.invalidate();
        resume.notify_one();
    };
    let (list, ()) = tokio::time::timeout(std::time::Duration::from_secs(2), async {
        tokio::join!(proxy.list_tools(&ctx), invalidate)
    })
    .await
    .unwrap();
    assert!(list.is_ok());
    assert!(proxy.inner.lists.tools.invalidate().is_none());
}

#[test]
fn all_three_input_responses_get_an_outer_envelope() {
    let ctx = context();
    let input = p::ServerResult::InputRequiredResult(p::InputRequiredResult::new(
        None,
        Some("backend".into()),
    ));
    assert!(
        matches!(forward::call(&ctx,input.clone()),Ok(p::CallToolResponse::InputRequired(ask)) if ask.request_state.as_deref()!=Some("backend"))
    );
    assert!(
        matches!(forward::read(&ctx,input.clone()),Ok(p::ReadResourceResponse::InputRequired(ask)) if ask.request_state.as_deref()!=Some("backend"))
    );
    assert!(
        matches!(forward::render(&ctx,input),Ok(p::GetPromptResponse::InputRequired(ask)) if ask.request_state.as_deref()!=Some("backend"))
    );
}

#[tokio::test]
async fn one_shared_subscription_refreshes_each_catalog() {
    use crate::{
        prompts::{Arguments, Prompt},
        resources::{Params, Resource},
        tools::Tool,
    };
    use tokio::time::{Duration, timeout};
    let backend = FastMCP::new("backend").tool(Tool::new(
        "existing",
        |_: Context, _: p::JsonObject| async { "unchanged" },
    ));
    let proxy = ProxyProvider::new(Client::connect(&backend).await.unwrap());
    let gateway = FastMCP::new("gateway")
        .add_provider(proxy.clone(), Some("zone"))
        .mask_error_details(true);
    let client = Client::connect(&gateway).await.unwrap();
    let mut changes = gateway.handle().subscribe();
    let limit = Duration::from_secs(2);
    assert_eq!(client.list_tools().await.unwrap()[0].name, "zone_existing");
    let result = client
        .call_tool("zone_existing", serde_json::json!({}))
        .await
        .unwrap();
    assert_eq!(result.text(), Some("unchanged"));
    client.list_prompts().await.unwrap();
    client.list_resources().await.unwrap();
    client.list_resource_templates().await.unwrap();

    let source = backend.handle();
    source
        .add_tool(Tool::new("work", |_: Context, _: p::JsonObject| async {
            Err::<String, _>(crate::tools::ToolError::new("private"))
        }))
        .unwrap();
    assert!(timeout(limit, changes.recv()).await.unwrap().unwrap().tools);
    let error = client
        .call_tool("zone_work", serde_json::json!({}))
        .await
        .unwrap_err();
    assert!(!error.to_string().contains("private"));

    source
        .add_prompt(Prompt::new("ask", |_: Context, _: Arguments| async {
            "ok"
        }))
        .unwrap();
    assert!(
        timeout(limit, changes.recv())
            .await
            .unwrap()
            .unwrap()
            .prompts
    );
    client
        .get_prompt("zone_ask", serde_json::json!({}))
        .await
        .unwrap();

    source
        .add_resource(Resource::new("demo://one", |_: Context, _: Params| async { "ok" }).unwrap())
        .unwrap();
    assert!(
        timeout(limit, changes.recv())
            .await
            .unwrap()
            .unwrap()
            .resources
    );
    client.read_resource("demo://zone/one").await.unwrap();

    source
        .add_resource(Resource::new("demo://{id}", |_: Context, _: Params| async { "ok" }).unwrap())
        .unwrap();
    assert!(
        timeout(limit, changes.recv())
            .await
            .unwrap()
            .unwrap()
            .resources
    );
    client.read_resource("demo://zone/two").await.unwrap();
    client.close().await.unwrap();
}
