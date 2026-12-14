//! Response caching through the in-memory client.
#![expect(clippy::unwrap_used, reason = "test fixture failures stop the case")]
#[path = "response_cache/live.rs"]
mod live;
#[path = "response_cache/rounds.rs"]
mod rounds;
#[path = "response_cache/storage.rs"]
mod storage;
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{CacheMethod, ResponseCachingMiddleware},
    protocol::JsonObject,
    tools::Tool,
};
use serde_json::json;
use std::sync::{
    Arc,
    atomic::{AtomicUsize, Ordering},
};

fn counting_tool() -> Tool {
    let calls = Arc::new(AtomicUsize::new(0));
    Tool::new("count", move |_: Context, _: JsonObject| {
        let n = calls.fetch_add(1, Ordering::Relaxed);
        async move { n.to_string() }
    })
}

async fn count(client: &Client, arg: usize) -> String {
    let result = client
        .call_tool_raw("count", json!({"arg":arg}))
        .await
        .unwrap();
    result.content[0].as_text().unwrap().text.clone()
}

#[tokio::test]
async fn a_change_invalidates_the_cached_call() {
    let cache = ResponseCachingMiddleware::new();
    let server = FastMCP::new("s")
        .tool(counting_tool())
        .middleware(cache.clone());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 2).await, "1");
    server.handle().notify_tools_changed();
    assert_eq!(count(&client, 1).await, "2");
    assert_eq!(cache.statistics(CacheMethod::CallTool).hits, 1);
    client.close().await.unwrap();
}

use fastmcp::{
    AccessToken, CancellationToken, RequestSnapshot,
    auth::AuthCheck,
    client::ClientExtension,
    middleware::CacheStatistics,
    prompts::{Arguments, Prompt},
    resources::{Params, Resource},
    store::{ManualClock, MemoryStore},
    visibility::Match,
};
use rstest::rstest;
use std::{
    sync::atomic::AtomicBool,
    time::{Duration, UNIX_EPOCH},
};

fn catalog(cache: ResponseCachingMiddleware) -> FastMCP {
    FastMCP::new("catalog")
        .resource(Resource::new("data://today", |_: Context, _: Params| async { "sunny" }).unwrap())
        .prompt(Prompt::new("forecast", |_: Context, _: Arguments| async {
            "weather?"
        }))
        .middleware(cache)
}

async fn browse(client: &Client) {
    assert_eq!(client.list_tools().await.unwrap().len(), 0);
    assert_eq!(client.list_prompts().await.unwrap()[0].name, "forecast");
    assert_eq!(
        client.list_resources().await.unwrap()[0].uri,
        "data://today"
    );
    assert_eq!(
        client
            .get_prompt("forecast", json!({}))
            .await
            .unwrap()
            .messages
            .len(),
        1
    );
    assert_eq!(
        client
            .read_resource("data://today")
            .await
            .unwrap()
            .contents
            .len(),
        1
    );
}

#[tokio::test]
async fn lists_including_empty_ones_prompts_and_reads_hit_separate_entries() {
    let cache = ResponseCachingMiddleware::default();
    let server = catalog(cache.clone());
    let client = Client::connect(&server).await.unwrap();
    browse(&client).await;
    browse(&client).await;
    let once = CacheStatistics {
        hits: 1,
        misses: 1,
        puts: 1,
    };
    assert_eq!(cache.statistics(CacheMethod::ListTools), once);
    assert_eq!(cache.statistics(CacheMethod::ListResources), once);
    assert_eq!(cache.statistics(CacheMethod::ListPrompts), once);
    assert_eq!(cache.statistics(CacheMethod::ReadResource), once);
    assert_eq!(cache.statistics(CacheMethod::GetPrompt), once);
    server.handle().notify_resource_updated("data://today");
    client.read_resource("data://today").await.unwrap();
    assert_eq!(cache.statistics(CacheMethod::ReadResource).puts, 2);
    client.close().await.unwrap();
}

#[tokio::test]
async fn old_writes_leave_and_a_refreshed_entry_expires() {
    let clock = ManualClock::new(UNIX_EPOCH);
    let cache = ResponseCachingMiddleware::new()
        .store(MemoryStore::new().with_clock(clock.clone()))
        .ttl(CacheMethod::CallTool, Duration::from_secs(5))
        .included_tools(["count"])
        .max_entries(2);
    assert!(format!("{cache:?}").contains("max_entries: 2"));
    let server = FastMCP::new("s").tool(counting_tool()).middleware(cache);
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 2).await, "1");
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 3).await, "2");
    assert_eq!(count(&client, 1).await, "3");
    clock.advance(Duration::from_secs(6));
    assert_eq!(count(&client, 1).await, "4");
    client.close().await.unwrap();
}

#[rstest]
#[case::denied(ResponseCachingMiddleware::new().included_tools(["count"]).excluded_tools(["count"]))]
#[case::unlisted(ResponseCachingMiddleware::new().included_tools(["other"]))]
#[case::disabled(ResponseCachingMiddleware::new().ttl(CacheMethod::CallTool,Duration::ZERO))]
#[case::too_large(ResponseCachingMiddleware::new().max_item_size(1))]
#[case::write_error(ResponseCachingMiddleware::new().ttl(CacheMethod::CallTool,Duration::MAX))]
#[tokio::test]
async fn uncached_results_still_reach_the_client(#[case] cache: ResponseCachingMiddleware) {
    let server = FastMCP::new("s").tool(counting_tool()).middleware(cache);
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "1");
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_auth_check_runs_again_even_when_it_allowed_the_last_call() {
    let allowed = Arc::new(AtomicBool::new(true));
    let flag = allowed.clone();
    let guarded = counting_tool().auth(AuthCheck::new(move |_| flag.load(Ordering::Relaxed)));
    let cache = ResponseCachingMiddleware::new();
    let server = FastMCP::new("s").tool(guarded).middleware(cache.clone());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(client.list_tools().await.unwrap().len(), 1);
    assert_eq!(count(&client, 1).await, "0");
    allowed.store(false, Ordering::Relaxed);
    assert_eq!(client.list_tools().await.unwrap().len(), 0);
    assert!(
        client
            .call_tool_raw("count", json!({"arg":1}))
            .await
            .is_err()
    );
    assert_eq!(cache.statistics(CacheMethod::CallTool).puts, 0);
    assert_eq!(cache.statistics(CacheMethod::ListTools).puts, 0);
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_disabled_tool_and_a_missing_tool_answer_identically() {
    let server = FastMCP::new("s")
        .tool(counting_tool())
        .middleware(ResponseCachingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(client.list_tools().await.unwrap().len(), 1);
    server.handle().disable(Match::default().names(["count"]));
    assert_eq!(client.list_tools().await.unwrap().len(), 0);
    let hidden = client
        .call_tool_raw("count", json!({"arg":1}))
        .await
        .unwrap_err();
    assert!(server.handle().remove_tool("count"));
    let missing = client
        .call_tool_raw("count", json!({"arg":1}))
        .await
        .unwrap_err();
    assert_eq!(hidden.to_string(), missing.to_string());
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_tenant_and_a_second_server_have_their_own_results() {
    let id = Arc::new(AtomicUsize::new(0));
    let tenant = id.clone();
    let cache = ResponseCachingMiddleware::new()
        .partition(move |_| tenant.load(Ordering::Relaxed).to_string());
    let a = FastMCP::new("s")
        .tool(counting_tool())
        .middleware(cache.clone());
    let b = FastMCP::new("s")
        .tool(counting_tool())
        .middleware(cache.clone());
    let one = Client::connect(&a).await.unwrap();
    assert_eq!(count(&one, 1).await, "0");
    id.store(1, Ordering::Relaxed);
    assert_eq!(count(&one, 1).await, "1");
    let two = Client::connect(&b).await.unwrap();
    assert_eq!(count(&two, 1).await, "0");
    assert_eq!(cache.statistics(CacheMethod::CallTool).puts, 3);
    one.close().await.unwrap();
    two.close().await.unwrap();
}

fn request(server: &FastMCP, subject: &str) -> Context {
    let mut token = AccessToken::new("same-token", "app", []);
    token.subject = Some(subject.to_owned());
    let snapshot: RequestSnapshot = serde_json::from_value(json!({
        "requestId":42,"method":"tools/call","meta":{},"accessToken":token
    }))
    .unwrap();
    Context::detached(&server.handle(), snapshot, (), CancellationToken::new()).unwrap()
}

#[tokio::test]
async fn verified_subjects_are_distinct_and_caller_rules_bypass_the_cache() {
    let cache = ResponseCachingMiddleware::new();
    let server = FastMCP::new("s")
        .tool(counting_tool())
        .middleware(cache.clone());
    let alice = request(&server, "alice");
    let bob = request(&server, "bob");
    assert_eq!(alice.list_tools().await.unwrap().len(), 1);
    assert_eq!(bob.list_tools().await.unwrap().len(), 1);
    assert_eq!(alice.list_tools().await.unwrap().len(), 1);
    assert_eq!(
        cache.statistics(CacheMethod::ListTools),
        CacheStatistics {
            hits: 1,
            misses: 2,
            puts: 2
        }
    );
    alice
        .disable_components(Match::default().names(["count"]))
        .await
        .unwrap();
    assert_eq!(alice.list_tools().await.unwrap().len(), 0);
    assert_eq!(cache.statistics(CacheMethod::ListTools).puts, 2);
    assert_eq!(bob.list_tools().await.unwrap().len(), 1);
}

#[tokio::test]
async fn a_live_resource_cannot_be_cached_through_a_tool() {
    let cache = ResponseCachingMiddleware::new().live(|uri| uri == "data://today");
    let tool = Tool::new("read", |ctx: Context, _: JsonObject| async move {
        ctx.read_resource("data://today").await.unwrap();
        "done"
    });
    let server = catalog(cache.clone()).tool(tool);
    let client = Client::connect(&server).await.unwrap();
    client.call_tool_raw("read", json!({})).await.unwrap();
    client.read_resource("data://today").await.unwrap();
    assert_eq!(cache.statistics(CacheMethod::ReadResource).puts, 0);
    assert_eq!(cache.statistics(CacheMethod::CallTool).puts, 0);
    client.close().await.unwrap();
}

#[tokio::test]
async fn anonymous_session_identifiers_are_never_replayed() {
    let tool = Tool::new("create", |ctx: Context, _: JsonObject| async move {
        tokio::spawn(async move { ctx.create_session().await.unwrap().to_string() })
            .await
            .unwrap()
    });
    let server = FastMCP::new("s")
        .tool(tool)
        .middleware(ResponseCachingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    let a = client.call_tool("create", json!({})).await.unwrap();
    let b = client.call_tool("create", json!({})).await.unwrap();
    assert_ne!(a.text(), b.text());
    client.close().await.unwrap();
}

struct Pin;
impl ClientExtension for Pin {
    fn identifier(&self) -> &'static str {
        "example/version"
    }
    fn request_meta(&self, _: &str) -> JsonObject {
        JsonObject::from_iter([("fastmcp".to_owned(), json!({"version":"1"}))])
    }
}

#[tokio::test]
async fn version_selection_separates_calls_with_identical_arguments() {
    let server = FastMCP::new("s")
        .tool(counting_tool().version("1"))
        .tool(Tool::new("count", |_: Context, _: JsonObject| async { "new" }).version("2"))
        .middleware(ResponseCachingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "new");
    let pinned = Client::builder()
        .extension(Pin)
        .connect(&server)
        .await
        .unwrap();
    assert_eq!(count(&pinned, 1).await, "0");
    assert_eq!(count(&pinned, 1).await, "0");
    client.close().await.unwrap();
    pinned.close().await.unwrap();
}

#[tokio::test]
async fn mounted_requests_do_not_share_a_childs_direct_cache() {
    let cache = ResponseCachingMiddleware::new();
    let child = FastMCP::new("child")
        .tool(counting_tool())
        .middleware(cache.clone());
    let parent = FastMCP::new("parent")
        .mount(&child, None)
        .middleware(cache.clone());
    let direct = Client::connect(&child).await.unwrap();
    assert_eq!(count(&direct, 1).await, "0");
    let mounted = Client::connect(&parent).await.unwrap();
    assert_eq!(count(&mounted, 1).await, "1");
    assert_eq!(count(&direct, 1).await, "0");
    direct.close().await.unwrap();
    mounted.close().await.unwrap();
}

#[tokio::test]
async fn a_hit_never_skips_middleware_registered_after_the_cache() {
    let cache = ResponseCachingMiddleware::new();
    let server = FastMCP::new("s")
        .tool(counting_tool())
        .middleware(cache.clone())
        .middleware(fastmcp::middleware::ResponseLimitingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "1");
    assert_eq!(
        cache.statistics(CacheMethod::CallTool),
        CacheStatistics::default()
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_resource_sees_the_latest_user_session_value() {
    let resource = Resource::new("data://state", |ctx: Context, _: Params| async move {
        let session = ctx.user_session().unwrap();
        session.get("value").await.unwrap().unwrap().to_string()
    })
    .unwrap();
    let cache = ResponseCachingMiddleware::new();
    let server = FastMCP::new("s")
        .resource(resource)
        .middleware(cache.clone());
    let caller = request(&server, "alice");
    let session = caller.user_session().unwrap();
    session.set("value", json!(1)).await.unwrap();
    let first = caller.read_resource("data://state").await.unwrap();
    session.set("value", json!(2)).await.unwrap();
    let second = caller.read_resource("data://state").await.unwrap();
    assert_eq!(json!(first.contents)[0]["text"], "1");
    assert_eq!(json!(second.contents)[0]["text"], "2");
    assert_eq!(cache.statistics(CacheMethod::ReadResource).puts, 0);
}

#[tokio::test]
async fn two_subjects_with_the_same_token_see_their_own_data() {
    let resource = Resource::new("data://subject", |ctx: Context, _: Params| async move {
        ctx.access_token().unwrap().subject.unwrap()
    })
    .unwrap();
    let cache = ResponseCachingMiddleware::new();
    let server = FastMCP::new("s")
        .resource(resource)
        .middleware(cache.clone());
    let alice = request(&server, "alice");
    let bob = request(&server, "bob");
    let first = alice.read_resource("data://subject").await.unwrap();
    let second = bob.read_resource("data://subject").await.unwrap();
    let third = alice.read_resource("data://subject").await.unwrap();
    assert_eq!(json!(first.contents)[0]["text"], "alice");
    assert_eq!(json!(second.contents)[0]["text"], "bob");
    assert_eq!(json!(third.contents)[0]["text"], "alice");
    assert_eq!(cache.statistics(CacheMethod::ReadResource).hits, 1);
}
