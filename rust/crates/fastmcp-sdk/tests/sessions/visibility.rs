//! Caller rules survive requests and follow the user through mounts.
use super::{alice, request};
use fastmcp::{
    Context, FastMCP,
    client::Client,
    sessions::SessionError,
    store::{AnyStore, ManualClock, MemoryStore, Store},
    visibility::Match,
};
use fastmcp::{
    protocol::{CallToolRequestParams, JsonObject},
    store::Ttl,
    tools::{Tool, ToolError},
    visibility::ComponentKind,
};
use serde_json::json;
use std::time::{Duration, UNIX_EPOCH};

const ALICE_RULES: &str =
    "user:d266e8abd17900b9b2d707c6241bd334cda8b432f8b97ba1696aae1f1f5fb534:_visibility_rules";

fn notes() -> FastMCP {
    FastMCP::new("notes").tool(Tool::new("read", |_: Context, _: JsonObject| async {
        "read"
    }))
}

#[tokio::test]
async fn user_rules_follow_the_identity_across_requests_and_mounts() {
    let child = notes();
    let s = FastMCP::new("root").mount(&child, Some("notes"));
    let who = request(&child, Some(&alice("a")));
    who.disable_components(Match::default().names(["read"]))
        .await
        .unwrap();
    let parent = request(&s, Some(&alice("a")));
    assert_eq!(parent.list_tools().await.unwrap().len(), 0);
    assert!(s.handle().find_tool("notes_read", &parent).await.is_none());
    assert!(
        s.handle()
            .served_tool("notes_read", &parent)
            .await
            .unwrap()
            .is_none()
    );
    let direct = CallToolRequestParams::new("notes_read");
    assert!(s.handle().call_tool(direct, parent.clone()).await.is_err());
    assert_eq!(
        request(&s, Some(&alice("b")))
            .list_tools()
            .await
            .unwrap()
            .len(),
        1
    );
    who.reset_visibility().await.unwrap();
    assert_eq!(parent.list_tools().await.unwrap().len(), 1);
}

#[tokio::test]
async fn identical_rules_replace_an_earlier_copy_and_expire_in_a_day() {
    let clock = ManualClock::new(UNIX_EPOCH);
    let store = AnyStore::new(MemoryStore::new().with_clock(clock.clone()));
    let s = notes()
        .session_store(store.clone())
        .max_caller_rules(1)
        .session_ttl(Duration::from_secs(42));
    let ctx = request(&s, Some(&alice("https://a.example")));
    let rule = Match::default().names(["read"]);
    ctx.disable_components(
        rule.clone()
            .components([ComponentKind::Tool, ComponentKind::Prompt]),
    )
    .await
    .unwrap();
    clock.advance(Duration::from_secs(100));
    ctx.disable_components(rule.components([
        ComponentKind::Prompt,
        ComponentKind::Tool,
        ComponentKind::Tool,
    ]))
    .await
    .unwrap();
    let raw = store
        .get("fastmcp_state", ALICE_RULES)
        .await
        .unwrap()
        .unwrap();
    assert_eq!(
        raw["value"],
        json!([{"enabled":false,"names":["read"],"keys":null,"tags":null,"version":null,"components":["prompt","tool"],"match_all":false}])
    );
    assert!(matches!(
        ctx.enable_components(Match::all()).await,
        Err(SessionError::TooManyRules)
    ));
    clock.advance(Duration::from_secs(86399));
    assert_eq!(ctx.list_tools().await.unwrap().len(), 0);
    clock.advance(Duration::from_secs(1));
    assert_eq!(ctx.list_tools().await.unwrap().len(), 1);
}

#[tokio::test]
async fn unknown_transport_does_not_grant_anonymous_process_access() {
    let ctx = request(&notes(), None);
    assert_eq!(
        ctx.disable_components(Match::all()).await,
        Err(SessionError::NoCaller)
    );
    assert_eq!(ctx.reset_visibility().await, Err(SessionError::NoCaller));
}

#[tokio::test]
async fn memory_rules_apply_now_and_to_the_next_request() {
    let s = notes()
        .disable(Match::default().names(["read"]))
        .max_caller_rules(0)
        .tool(Tool::new(
            "show",
            |ctx: Context, _: JsonObject| async move {
                ctx.enable_components(Match::all()).await?;
                Ok::<_, ToolError>(ctx.server().get_tool("read").is_some())
            },
        ));
    let c = Client::connect(&s).await.unwrap();
    assert_eq!(c.list_tools().await.unwrap().len(), 1);
    let r = c.call_tool_raw("show", json!({})).await.unwrap();
    assert_eq!(r.content[0].as_text().unwrap().text, "true");
    assert_eq!(c.list_tools().await.unwrap().len(), 2);
    let read = c.call_tool_raw("read", json!({})).await.unwrap();
    assert_eq!(read.content[0].as_text().unwrap().text, "read");
    assert!(s.handle().get_tool("read").is_none());
    c.close().await.unwrap();
}

#[tokio::test]
async fn corrupt_rules_fail_closed_and_can_be_reset() {
    let store = AnyStore::new(MemoryStore::new());
    let s = notes().session_store(store.clone());
    let key = ALICE_RULES;
    let bad = JsonObject::from_iter([("value".into(), json!("sensitive"))]);
    store
        .put("fastmcp_state", key, bad, Ttl::Never)
        .await
        .unwrap();
    let ctx = request(&s, Some(&alice("https://a.example")));
    assert!(ctx.list_tools().await.is_err());
    assert_eq!(
        ctx.disable_components(Match::all()).await,
        Err(SessionError::Storage)
    );
    ctx.reset_visibility().await.unwrap();
    assert_eq!(ctx.list_tools().await.unwrap().len(), 1);
}

#[tokio::test]
async fn nested_calls_refresh_after_a_concurrent_change() {
    use std::sync::Arc;
    use tokio::sync::Notify;
    let running = Arc::new(Notify::new());
    let resume = Arc::new(Notify::new());
    let gate = (running.clone(), resume.clone());
    let s = notes()
        .tool(Tool::new("inspect", move |ctx: Context, _: JsonObject| {
            let (running, resume) = gate.clone();
            async move {
                running.notify_one();
                resume.notified().await;
                Ok::<_, ToolError>(ctx.list_tools().await?.len())
            }
        }))
        .tool(Tool::new(
            "hide",
            |ctx: Context, _: JsonObject| async move {
                ctx.disable_components(Match::default().names(["read"]))
                    .await?;
                Ok::<_, ToolError>("hidden")
            },
        ));
    let client = Client::connect(&s).await.unwrap();
    let inspect = client.call_tool_raw("inspect", json!({}));
    let update = async {
        running.notified().await;
        client.call_tool_raw("hide", json!({})).await.unwrap();
        resume.notify_one();
    };
    let (result, ()) = tokio::time::timeout(Duration::from_secs(5), async {
        tokio::join!(inspect, update)
    })
    .await
    .unwrap();
    assert_eq!(result.unwrap().content[0].as_text().unwrap().text, "2");
    client.close().await.unwrap();
}

#[tokio::test]
async fn corrupt_process_rules_fail_before_dispatch() {
    let store = AnyStore::new(MemoryStore::new());
    let s = notes().session_store(store.clone());
    let client = Client::connect(&s).await.unwrap();
    store
        .put(
            "fastmcp_state",
            "process:_visibility_rules",
            JsonObject::from_iter([("value".into(), json!("private"))]),
            Ttl::Never,
        )
        .await
        .unwrap();
    let error = client.list_tools().await.unwrap_err().to_string();
    assert!(error.contains("Session storage unavailable."), "{error}");
    assert!(!error.contains("private"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn versioned_rules_round_trip_with_null_bounds() {
    use fastmcp::versions::VersionSpec;
    let store = AnyStore::new(MemoryStore::new());
    let s = notes().session_store(store.clone());
    let ctx = request(&s, Some(&alice("https://a.example")));
    ctx.disable_components(
        Match::default()
            .tags(["review"])
            .version(VersionSpec::exact("2")),
    )
    .await
    .unwrap();
    let raw = store
        .get("fastmcp_state", ALICE_RULES)
        .await
        .unwrap()
        .unwrap();
    assert_eq!(
        raw["value"][0]["version"],
        json!({"eq":"2","lt":null,"gte":null})
    );
    assert_eq!(ctx.list_tools().await.unwrap().len(), 1);
}
