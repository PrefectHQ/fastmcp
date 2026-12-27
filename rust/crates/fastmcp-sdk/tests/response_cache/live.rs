//! Request-dependent data populated before a cache lookup.
use super::{
    CacheMethod, Client, Context, FastMCP, JsonObject, ResponseCachingMiddleware, Tool, count,
    request,
};
use fastmcp::{
    middleware::{Middleware, Next, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse},
    sessions::Session,
    skills::{Skill, SkillCatalogProvider},
};
use std::{
    collections::BTreeMap,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
};

#[tokio::test]
async fn resource_lists_follow_the_live_skill_catalog() {
    let cache = ResponseCachingMiddleware::new().live(|_| false);
    let version = Arc::new(AtomicUsize::new(1));
    let current = version.clone();
    let source = SkillCatalogProvider::new(move |_| {
        let revision = current.load(Ordering::Relaxed);
        async move {
            let name = format!("guide-{revision}");
            let skill = Skill::new(&name, "A guide.", format!("Revision {revision}"))?;
            Ok(BTreeMap::from([(name, skill)]))
        }
    });
    let server = FastMCP::new("s")
        .skill_source(source)
        .middleware(cache.clone());
    let client = Client::connect(&server).await.unwrap();
    let first = client.list_resources().await.unwrap();
    assert_eq!(first[0].uri, "skill://guide-1/SKILL.md");
    client.read_resource(&first[0].uri).await.unwrap();
    version.store(2, Ordering::Relaxed);
    assert_eq!(
        client.list_resources().await.unwrap()[0].uri,
        "skill://guide-2/SKILL.md"
    );
    assert!(client.read_resource(&first[0].uri).await.is_err());
    assert_eq!(cache.statistics(CacheMethod::ListResources).puts, 0);
    client.close().await.unwrap();
}

struct NewSession;
impl Middleware for NewSession {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let id = ctx.create_session().await.unwrap();
        ctx.insert(ctx.get_session(&id).await.unwrap());
        next.run(params, ctx).await
    }
}

#[tokio::test]
async fn a_session_resolved_before_the_cache_is_private_to_that_request() {
    let server = FastMCP::new("s")
        .tool(Tool::new(
            "count",
            |ctx: Context, _: JsonObject| async move {
                ctx.get::<Session>().unwrap().id().unwrap().to_string()
            },
        ))
        .middleware(NewSession)
        .middleware(ResponseCachingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    assert_ne!(count(&client, 1).await, count(&client, 1).await);
    client.close().await.unwrap();
}

struct Tenant(AtomicUsize);
impl Middleware for Tenant {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        ctx.insert(self.0.fetch_add(1, Ordering::Relaxed));
        next.run(params, ctx).await
    }
}

#[tokio::test]
async fn request_data_injected_by_an_outer_layer_stays_local() {
    let server = FastMCP::new("s")
        .tool(Tool::new(
            "count",
            |ctx: Context, _: JsonObject| async move { ctx.get::<usize>().unwrap().to_string() },
        ))
        .middleware(Tenant(AtomicUsize::new(0)))
        .middleware(ResponseCachingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "1");
    client.close().await.unwrap();
}

struct EarlierSession(Session);
impl Middleware for EarlierSession {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        self.0.id().unwrap();
        next.run(params, ctx).await
    }
}

#[tokio::test]
async fn an_existing_session_read_by_an_outer_layer_prevents_hits() {
    let server = FastMCP::new("s").tool(super::counting_tool());
    let caller = request(&server, "alice");
    let id = caller.create_session().await.unwrap();
    let session = caller.get_session(&id).await.unwrap();
    let server = server
        .middleware(EarlierSession(session))
        .middleware(ResponseCachingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "1");
    client.close().await.unwrap();
}

struct CheckSession;
impl Middleware for CheckSession {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        assert!(ctx.user_session().is_err());
        next.run(params, ctx).await
    }
}

#[tokio::test]
async fn resolving_a_session_before_lookup_bypasses_the_cache_without_an_insert() {
    let server = FastMCP::new("s")
        .tool(super::counting_tool())
        .middleware(CheckSession)
        .middleware(ResponseCachingMiddleware::new());
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "1");
    client.close().await.unwrap();
}

use super::{Arguments, Params, Prompt, Resource, json};

fn tenants() -> (Context, Context, ResponseCachingMiddleware) {
    let cache = ResponseCachingMiddleware::new();
    let server = FastMCP::new("s")
        .resource(
            Resource::new("data://tenant", |ctx: Context, _: Params| async move {
                ctx.get::<String>().unwrap()
            })
            .unwrap(),
        )
        .prompt(Prompt::new(
            "tenant",
            |ctx: Context, _: Arguments| async move { ctx.get::<String>().unwrap() },
        ))
        .middleware(cache.clone());
    let a = request(&server, "alice");
    let b = request(&server, "alice");
    a.insert("north".to_owned());
    b.insert("south".to_owned());
    (a, b, cache)
}

#[tokio::test]
async fn detached_resource_reads_respect_data_inserted_before_dispatch() {
    let (a, b, cache) = tenants();
    let first = a.read_resource("data://tenant").await.unwrap();
    let second = b.read_resource("data://tenant").await.unwrap();
    assert_eq!(json!(first.contents)[0]["text"], "north");
    assert_eq!(json!(second.contents)[0]["text"], "south");
    assert_eq!(cache.statistics(CacheMethod::ReadResource).puts, 0);
}

#[tokio::test]
async fn detached_prompts_respect_data_inserted_before_dispatch() {
    let (a, b, cache) = tenants();
    let first = a.get_prompt("tenant", None).await.unwrap();
    let second = b.get_prompt("tenant", None).await.unwrap();
    assert_eq!(json!(first.messages)[0]["content"]["text"], "north");
    assert_eq!(json!(second.messages)[0]["content"]["text"], "south");
    assert_eq!(cache.statistics(CacheMethod::GetPrompt).puts, 0);
}
