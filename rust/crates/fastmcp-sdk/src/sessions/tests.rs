//! A caller rule affects only the listeners for that identity, even when
//! another change is queued before they read the first event.

use crate::{
    AccessToken, CancellationToken, Changed, Changes, Context, FastMCP,
    auth::Listener,
    protocol::JsonObject,
    server::changes::Event,
    store::{AnyStore, MemoryStore, Store, Ttl},
    tools::Tool,
    visibility::Match,
};
use serde_json::json;
use std::time::Duration;

fn request(server: &FastMCP, user: &str) -> Context {
    let snapshot=serde_json::from_value(json!({"requestId":1,"method":"tools/call","meta":{},"accessToken":AccessToken::new("token",user,[])})).unwrap();
    Context::detached(&server.handle(), snapshot, (), CancellationToken::new()).unwrap()
}

async fn next(changes: &mut Changes) -> Event {
    tokio::time::timeout(Duration::from_secs(2), changes.recv_event())
        .await
        .unwrap()
        .unwrap()
}

fn read() -> Tool {
    Tool::new("read", |_: Context, _: JsonObject| async { "ok" })
}

#[tokio::test]
async fn listeners_receive_only_their_own_list_changes() {
    let s = FastMCP::new("s").tool(read());
    let mut changes = s.handle().subscribe();
    let ctx = request(&s, "a");
    let a = Listener::new(ctx.clone());
    let b = Listener::new(request(&s, "b"));
    ctx.disable_components(Match::all()).await.unwrap();
    ctx.reset_visibility().await.unwrap();
    let hide = next(&mut changes).await;
    let show = next(&mut changes).await;
    assert_eq!(a.changes(&hide).await, Changed::TOOLS);
    assert_eq!(a.changes(&show).await, Changed::TOOLS);
    assert_eq!(b.changes(&hide).await, Changed::NONE);
    assert_eq!(b.changes(&show).await, Changed::NONE);
}

#[tokio::test]
async fn listeners_can_reenable_a_registration_hidden_by_the_server() {
    let s = FastMCP::new("s").disable(Match::all());
    let ctx = request(&s, "a");
    ctx.enable_components(Match::all()).await.unwrap();
    let a = Listener::new(ctx);
    let b = Listener::new(request(&s, "b"));
    let mut changes = s.handle().subscribe();
    s.handle().add_tool(read()).unwrap();
    let event = next(&mut changes).await;
    assert_eq!(a.changes(&event).await, Changed::TOOLS);
    assert_eq!(b.changes(&event).await, Changed::NONE);
    s.handle().enable(Match::all());
    let event = next(&mut changes).await;
    assert_eq!(a.changes(&event).await, Changed::NONE);
    assert_eq!(b.changes(&event).await, Changed::TOOLS);
}

#[tokio::test]
async fn unreadable_rules_suppress_notifications() {
    let store = AnyStore::new(MemoryStore::new());
    let s = FastMCP::new("s").session_store(store.clone());
    let ctx = request(&s, "a");
    store
        .put(
            "fastmcp_state",
            &ctx.rules_key().unwrap(),
            JsonObject::new(),
            Ttl::Never,
        )
        .await
        .unwrap();
    let listener = Listener::new(ctx);
    let mut changes = s.handle().subscribe();
    s.handle().add_tool(read()).unwrap();
    assert_eq!(
        listener.changes(&next(&mut changes).await).await,
        Changed::NONE
    );
    assert!(!listener.hears_update("notes://one").await);
}

#[tokio::test]
async fn a_shared_child_has_one_snapshot_across_mounts_and_lookups() {
    let child = FastMCP::new("child").tool(read());
    let s = FastMCP::new("s")
        .mount(&child, Some("x"))
        .mount(&child, Some("y"));
    let ctx = request(&s, "a");
    let who = request(&child, "a");
    let scope = super::Scope::request(&ctx).await.unwrap();
    who.disable_components(Match::all()).await.unwrap();
    scope
        .run(async {
            assert!(child.handle().find_tool("read", &who).await.is_some());
            assert_eq!(ctx.list_tools().await.unwrap().len(), 0);
        })
        .await;
}

#[tokio::test]
async fn reading_an_unrelated_method_needs_no_rules() {
    let s = FastMCP::new("s");
    let ctx = request(&s, "a").for_call(crate::context::Incoming::method("ping"));
    assert!(super::Scope::request(&ctx).await.is_ok());
}

#[tokio::test]
async fn editing_another_callers_rules_never_changes_this_requests_lookups() {
    let s = FastMCP::new("s").tool(read());
    let other = FastMCP::new("other").tool(read());
    let ctx = request(&s, "a");
    let scope = super::Scope::request(&ctx).await.unwrap();
    scope
        .run(async {
            request(&s, "b")
                .disable_components(Match::all())
                .await
                .unwrap();
            request(&other, "a")
                .disable_components(Match::all())
                .await
                .unwrap();
            assert!(ctx.server().get_tool("read").is_some());
            let params = crate::protocol::CallToolRequestParams::new("read");
            ctx.server().call_tool(params, ctx.clone()).await.unwrap();
            ctx.disable_components(Match::all()).await.unwrap();
            assert!(ctx.server().get_tool("read").is_none());
        })
        .await;
}

#[tokio::test]
async fn a_caller_can_see_a_diamond_change_through_one_intermediate_mount() {
    let leaf = FastMCP::new("leaf");
    let left = FastMCP::new("left")
        .mount(&leaf, None)
        .disable(Match::all());
    let right = FastMCP::new("right")
        .mount(&leaf, None)
        .disable(Match::all());
    let top = FastMCP::new("top")
        .mount(&left, Some("left"))
        .mount(&right, Some("right"));
    request(&right, "a")
        .enable_components(Match::default().names(["read"]))
        .await
        .unwrap();
    let a = Listener::new(request(&top, "a"));
    let b = Listener::new(request(&top, "b"));
    let mut changes = top.handle().subscribe();

    leaf.handle().add_tool(read()).unwrap();
    let event = next(&mut changes).await;

    assert_eq!(a.changes(&event).await, Changed::TOOLS);
    assert_eq!(b.changes(&event).await, Changed::NONE);
    assert_eq!(changes.try_recv(), None);
}
