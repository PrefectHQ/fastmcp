//! Session ownership, lifetime and shared state across requests.
#![expect(clippy::unwrap_used, reason = "test fixture failures stop the case")]

#[path = "sessions/quota.rs"]
mod quota;
#[path = "sessions/visibility.rs"]
mod visibility;

use std::time::{Duration, UNIX_EPOCH};

use fastmcp::{
    AccessToken, CancellationToken, Context, FastMCP, RequestSnapshot,
    client::Client,
    sessions::{SessionError, SessionId, SessionProvider, UserSession},
    store::{AnyStore, ManualClock, MemoryStore, Store},
};
use serde_json::json;

fn alice(issuer: &str) -> AccessToken {
    let mut token = AccessToken::new("secret", "app", []);
    token.subject = Some("alice".into());
    token.claims.insert("iss".into(), json!(issuer));
    token
}

fn request(server: &FastMCP, token: Option<&AccessToken>) -> Context {
    let snapshot: RequestSnapshot = serde_json::from_value(json!({
        "requestId": 42, "method":"tools/call", "meta":{}, "accessToken":token
    }))
    .unwrap();
    Context::detached(&server.handle(), snapshot, (), CancellationToken::new()).unwrap()
}

#[tokio::test]
async fn the_whole_principal_owns_the_user_bucket() {
    let store = AnyStore::new(MemoryStore::new());
    let server = FastMCP::new("notes").session_store(store.clone());
    let token = alice("https://a.example");
    let ctx = request(&server, Some(&token));
    let session: UserSession = ctx.extract().await.unwrap();
    session.delete("absent").await.unwrap();
    assert_eq!(session.get("absent").await.unwrap(), None);
    session.set("key", json!(["mine"])).await.unwrap();
    assert!(session.id().is_none());
    let doc = store
        .get(
            "fastmcp_state",
            "session:d266e8abd17900b9b2d707c6241bd334cda8b432f8b97ba1696aae1f1f5fb534:_user",
        )
        .await
        .unwrap()
        .unwrap();
    assert_eq!(doc["value"], json!({"state":{"key":["mine"]}}));
    let other = request(&server, Some(&alice("https://b.example")));
    assert_eq!(
        other.user_session().unwrap().get("key").await.unwrap(),
        None
    );
    let next = request(&server, Some(&token));
    assert_eq!(
        next.user_session().unwrap().get("key").await.unwrap(),
        Some(json!(["mine"]))
    );
}

#[tokio::test]
async fn user_buckets_require_authentication() {
    let ctx = request(&FastMCP::new("s"), None);
    assert!(matches!(
        ctx.user_session(),
        Err(SessionError::SessionAuthError)
    ));
    assert!(
        ctx.extract::<Option<UserSession>>()
            .await
            .unwrap()
            .is_none()
    );
}

#[tokio::test]
async fn a_foreign_or_ended_session_is_indistinguishable_from_a_missing_one() {
    let s = FastMCP::new("s");
    let ctx = request(&s, Some(&alice("a")));
    let id = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&id).await.unwrap();
    assert_eq!(session.id(), Some(&id));
    session.set("_created", json!(1)).await.unwrap();
    session.delete("_created").await.unwrap();
    assert_eq!(session.get("_created").await.unwrap(), None);
    session.set("token", json!("value")).await.unwrap();
    session.clear().await.unwrap();
    assert_eq!(
        ctx.get_session(&id)
            .await
            .unwrap()
            .get("token")
            .await
            .unwrap(),
        None
    );
    let foreign = request(&s, Some(&alice("b")));
    assert!(matches!(
        foreign.end_session(&id).await,
        Err(SessionError::InvalidSession)
    ));
    assert!(matches!(
        foreign.get_session(&id).await,
        Err(SessionError::InvalidSession)
    ));
    assert!(matches!(
        ctx.get_session(&SessionId::from("_user")).await,
        Err(SessionError::InvalidSession)
    ));
    ctx.end_session(&id).await.unwrap();
    assert!(matches!(
        session.set("later", json!(1)).await,
        Err(SessionError::InvalidSession)
    ));
    assert!(matches!(
        ctx.get_session(&id).await,
        Err(SessionError::InvalidSession)
    ));
}

#[tokio::test]
async fn expiry_honors_writes_and_releases_the_caller_slot() {
    let clock = ManualClock::new(UNIX_EPOCH);
    let s = FastMCP::new("s")
        .session_store(MemoryStore::new().with_clock(clock.clone()))
        .max_caller_sessions(1)
        .session_ttl(Duration::from_secs(10));
    let ctx = request(&s, None);
    let id = ctx.create_session().await.unwrap();
    clock.advance(Duration::from_secs(9));
    let first = ctx.get_session(&id).await.unwrap();
    first.set("x", json!(7)).await.unwrap();
    clock.advance(Duration::from_secs(2));
    assert!(matches!(
        ctx.create_session().await,
        Err(SessionError::TooManySessions)
    ));
    clock.advance(Duration::from_secs(8));
    assert!(matches!(
        ctx.get_session(&id).await,
        Err(SessionError::InvalidSession)
    ));
    assert_ne!(id, ctx.create_session().await.unwrap());
}

#[tokio::test]
async fn zero_disables_the_limits() {
    let clock = ManualClock::new(UNIX_EPOCH);
    let s = FastMCP::new("s")
        .session_store(MemoryStore::new().with_clock(clock.clone()))
        .max_caller_sessions(0)
        .max_session_size(0)
        .session_ttl(Duration::ZERO);
    let ctx = request(&s, None);
    let id = ctx.create_session().await.unwrap();
    clock.advance(Duration::from_secs(100_000));
    let session = ctx.get_session(&id).await.unwrap();
    session.set("x", json!("x".repeat(1 << 20))).await.unwrap();
    session.end().await.unwrap();
}

#[tokio::test]
async fn a_failed_write_leaves_the_stored_state_unchanged() {
    let server = FastMCP::new("s").max_session_size(96);
    let ctx = request(&server, None);
    let id = ctx.create_session().await.unwrap();
    let s = ctx.get_session(&id).await.unwrap();
    s.set("x", json!(true)).await.unwrap();
    assert!(matches!(
        s.set("x", json!("a".repeat(96))).await,
        Err(SessionError::TooLarge)
    ));
    assert_eq!(s.get("x").await.unwrap(), Some(json!(true)));
}

#[tokio::test]
async fn session_provider_lifecycle_is_namespaced() {
    let s = FastMCP::new("s")
        .add_provider(SessionProvider, Some("notes"))
        .mask_error_details(true);
    let c = Client::connect(&s).await.unwrap();
    let tools = c.list_tools().await.unwrap();
    let end = tools
        .iter()
        .find(|t| t.name == "notes_end_session")
        .unwrap();
    let schema = json!(end.input_schema);
    assert_eq!(schema["properties"]["session_id"]["type"], "string");
    assert!(
        schema["properties"]["session_id"]["description"]
            .as_str()
            .unwrap()
            .contains("create a session")
    );
    let r = c
        .call_tool_raw("notes_create_session", json!({}))
        .await
        .unwrap();
    let id = r.content[0].as_text().unwrap().text.clone();
    assert_eq!(id.len(), 36);
    let args = json!({"session_id":id});
    let r = c
        .call_tool_raw("notes_end_session", args.clone())
        .await
        .unwrap();
    assert_eq!(r.content[0].as_text().unwrap().text, "session ended");
    let r = c.call_tool_raw("notes_end_session", args).await.unwrap();
    assert_eq!(
        r.content[0].as_text().unwrap().text,
        "Invalid or unknown session."
    );
    c.close().await.unwrap();
}

#[tokio::test]
async fn bearer_ids_are_redacted_and_unicode_owners_use_the_python_digest() {
    let store = AnyStore::new(MemoryStore::new());
    let s = FastMCP::new("notes").session_store(store.clone());
    let ctx = request(&s, Some(&alice("tëst🌊")));
    let id = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&id).await.unwrap();
    assert!(!format!("{id:?} {session:?}").contains(id.as_str()));
    let key =
        format!("session:39ba7c581e2f1d2dff76b058b78a256341ada05e806eb81de8ecf0494700a194:{id}");
    let state = store.get("fastmcp_state", &key).await.unwrap().unwrap();
    assert!(state["value"]["_created"].is_number());
    session.delete("absent").await.unwrap();
    session.set("anything", json!(null)).await.unwrap();
    assert_eq!(session.get("anything").await.unwrap(), Some(json!(null)));
}

#[tokio::test]
async fn ending_releases_a_slot_while_the_index_is_live() {
    let s = FastMCP::new("notes").max_caller_sessions(1);
    let ctx = request(&s, None);
    let id = ctx.create_session().await.unwrap();
    ctx.end_session(&id).await.unwrap();
    assert_ne!(ctx.create_session().await.unwrap(), id);
}

#[tokio::test]
async fn store_details_are_hidden_even_when_errors_are_unmasked() {
    let s = FastMCP::new("notes").session_ttl(Duration::MAX);
    let ctx = request(&s, None);
    let error = ctx.create_session().await.unwrap_err();
    assert_eq!(error.to_string(), "Session storage unavailable.");
}

#[test]
fn public_errors_describe_the_problem_without_exposing_state() {
    assert!(
        SessionError::SessionAuthError
            .to_string()
            .contains("authenticated")
    );
    assert!(
        SessionError::NoCaller
            .to_string()
            .contains("local transport")
    );
    assert!(
        SessionError::TooManySessions
            .to_string()
            .contains("end_session")
    );
    assert!(
        SessionError::TooManyRules
            .to_string()
            .contains("visibility")
    );
    assert!(SessionError::TooLarge.to_string().contains("size"));
    let prompt = fastmcp::prompts::PromptError::from(SessionError::InvalidSession);
    let resource = fastmcp::resources::ResourceError::from(SessionError::InvalidSession);
    assert_eq!(prompt.to_string(), "Invalid or unknown session.");
    assert_eq!(resource.to_string(), "Invalid or unknown session.");
}

#[tokio::test]
async fn an_unknown_provider_tool_is_left_for_the_next_provider() {
    use fastmcp::{protocol::CallToolRequestParams, providers::Provider};
    let ctx = request(&FastMCP::new("s"), None);
    assert!(
        SessionProvider
            .call_tool(CallToolRequestParams::new("other"), ctx)
            .await
            .unwrap()
            .is_none()
    );
}
