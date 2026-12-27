//! A server with webhook delivery behind its real HTTP service, the
//! requests a 2026-07-28 client sends it, and the event type the tests
//! subscribe to.

use std::{
    io,
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
    },
    time::{Duration, SystemTime},
};

use axum::body::Body;
use fastmcp::{
    AccessToken, Context, FastMCP, Running,
    store::{AnyStore, ManualClock, MemoryStore, Store, StoreError, Ttl},
    transport::HttpService,
};
use fastmcp_events::{
    BoxError, Event, EventError, EventType, EventsExtension, MemoryLog, Webhooks,
};
use http::Request;
use http_body_util::BodyExt as _;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};
use tower::ServiceExt as _;

use crate::receiver::Receiver;

pub(crate) const COLLECTION: &str = "fastmcp-events-webhooks";

/// A started server and its HTTP service.
pub(crate) struct Harness {
    service: HttpService,
    running: Running,
}

impl Harness {
    pub(crate) async fn new(mcp: FastMCP) -> Self {
        let running = mcp.start().await.unwrap();
        let service = mcp.http_service().unwrap();
        Self { service, running }
    }

    pub(crate) async fn stop(self) {
        self.service.shutdown();
        self.running.stop().await;
    }

    /// The last JSON-RPC message answering `method` with `params`, sent by
    /// `token`'s client, or anonymously.
    pub(crate) async fn call(
        &self,
        method: &str,
        params: Value,
        token: Option<AccessToken>,
    ) -> Value {
        let mut params = params;
        params["_meta"] = json!({
            "io.modelcontextprotocol/protocolVersion": "2026-07-28",
            "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
            "io.modelcontextprotocol/clientCapabilities": {},
        });
        let name = params["name"].as_str().unwrap_or_default().to_owned();
        let body = json!({ "jsonrpc": "2.0", "id": 7, "method": method, "params": params });
        let mut request = Request::post("/mcp")
            .header("host", "localhost")
            .header("accept", "application/json, text/event-stream")
            .header("content-type", "application/json")
            .header("mcp-protocol-version", "2026-07-28")
            .header("mcp-method", method)
            .header("mcp-name", name)
            .body(Body::from(body.to_string()))
            .unwrap();
        if let Some(token) = token {
            request.extensions_mut().insert(token);
        }
        let response = self.service.clone().oneshot(request).await.unwrap();
        let body = response.into_body().collect().await.unwrap().to_bytes();
        let body = String::from_utf8_lossy(&body);
        let message = serde_json::from_str::<Value>(&body).ok().or_else(|| {
            body.lines()
                .filter_map(|line| line.strip_prefix("data:"))
                .filter_map(|data| serde_json::from_str(data.trim()).ok())
                .next_back()
        });
        message.unwrap()
    }
}

/// A token for `client`.
pub(crate) fn token(client: &str) -> AccessToken {
    let mut token = AccessToken::new("bearer-secret", client, vec!["read".to_owned()]);
    token.subject = Some(format!("{client}-user"));
    token
}

/// A commit was pushed.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
pub(crate) struct Commit {
    pub(crate) repo: String,
    pub(crate) n: u32,
}

#[derive(Serialize, Deserialize, JsonSchema)]
pub(crate) struct ByRepo {
    repo: String,
}

/// What the commit filter saw and does: the tokens it ran with, and
/// whether it refuses everyone.
#[derive(Default)]
pub(crate) struct Gate {
    pub(crate) seen: Mutex<Vec<Option<AccessToken>>>,
    pub(crate) revoked: AtomicBool,
}

impl Gate {
    pub(crate) fn revoke(&self) {
        self.revoked.store(true, Ordering::SeqCst);
    }

    pub(crate) fn tokens(&self) -> Vec<Option<AccessToken>> {
        self.seen.lock().unwrap().clone()
    }
}

/// A store that fails every call once `failing` is set, with an error
/// whose text must never reach a client.
#[derive(Clone, Debug)]
pub(crate) struct Flaky {
    inner: AnyStore,
    pub(crate) failing: Arc<AtomicBool>,
    pub(crate) lose_event_index: Arc<AtomicBool>,
    clock: ManualClock,
    rejected_write: Arc<Mutex<Option<(String, Duration)>>>,
    takeover: Arc<Mutex<Option<String>>>,
}

impl Flaky {
    pub(crate) fn take_over_after_lease_read(&self, id: &str) {
        *self.takeover.lock().unwrap() = Some(id.to_owned());
    }

    pub(crate) fn reject_writes_to(&self, key: String, delay: Duration) {
        *self.rejected_write.lock().unwrap() = Some((key, delay));
    }

    fn check(&self) -> Result<(), StoreError> {
        if self.failing.load(Ordering::SeqCst) {
            return Err(io::Error::other("redis://admin:hunter2@db refused").into());
        }
        Ok(())
    }
}

impl Store for Flaky {
    async fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> Result<Option<Map<String, Value>>, StoreError> {
        self.check()?;
        let result = self.inner.get(collection, key).await?;
        let takeover = self
            .takeover
            .lock()
            .unwrap()
            .take_if(|id| key.strip_prefix("sub-") == Some(id.as_str()));
        if let Some(id) = takeover {
            let replacement = Map::from_iter([("by".into(), json!("second"))]);
            self.inner
                .put(
                    collection,
                    &format!("sending-{id}"),
                    replacement,
                    Ttl::After(Duration::from_secs(30)),
                )
                .await?;
        }
        Ok(result)
    }

    async fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        self.check()?;
        if let Some((_, delay)) = self
            .rejected_write
            .lock()
            .unwrap()
            .as_ref()
            .filter(|(target, _)| target == key)
        {
            self.clock.advance(*delay);
            return Err(io::Error::other("failed to write subscription data").into());
        }
        if self.lose_event_index.load(Ordering::SeqCst) && key.starts_with("index-") {
            return Ok(());
        }
        self.inner.put(collection, key, value, ttl).await
    }

    async fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.check()?;
        if self.lose_event_index.load(Ordering::SeqCst) && key.starts_with("index-") {
            return Ok(true);
        }
        self.inner.put_if_absent(collection, key, value, ttl).await
    }

    async fn put_if_present(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.check()?;
        self.inner.put_if_present(collection, key, value, ttl).await
    }

    async fn delete(&self, collection: &str, key: &str) -> Result<bool, StoreError> {
        self.check()?;
        self.inner.delete(collection, key).await
    }
}

pub(crate) struct Fixture<R = Receiver> {
    pub(crate) harness: Harness,
    pub(crate) events: EventsExtension,
    pub(crate) commits: EventType<Commit>,
    pub(crate) receiver: R,
    pub(crate) clock: ManualClock,
    pub(crate) store: Flaky,
    pub(crate) gate: Arc<Gate>,
    pub(crate) secret: String,
}

/// Options for [`fixture_with`].
pub(crate) struct Options {
    pub(crate) sender: bool,
    pub(crate) buffer: usize,
    pub(crate) webhooks: fn(Webhooks) -> Webhooks,
}

impl Default for Options {
    fn default() -> Self {
        Self {
            sender: false,
            buffer: 1_000,
            webhooks: |webhooks| webhooks,
        }
    }
}

pub(crate) async fn fixture() -> Fixture {
    fixture_with(Options::default()).await
}

pub(crate) async fn fixture_with(options: Options) -> Fixture {
    let receiver = Receiver::start().await;
    let webhooks = Webhooks::new()
        .root_certificate(receiver.cert.clone())
        .allow_private_addresses();
    server(options, receiver, webhooks).await
}

pub(crate) async fn without_receiver() -> Fixture<()> {
    server(Options::default(), (), Webhooks::new()).await
}

#[tokio::test]
async fn a_late_webhook_write_cannot_restore_a_removed_subscription() {
    let f = without_receiver().await;
    assert!(
        !f.store
            .put_if_present("subscriptions", "gone", Map::new(), Ttl::Never)
            .await
            .unwrap()
    );
}

async fn server<R>(options: Options, receiver: R, webhooks: Webhooks) -> Fixture<R> {
    let clock = ManualClock::new(SystemTime::now());
    let store = Flaky {
        inner: AnyStore::new(MemoryStore::new().with_clock(clock.clone())),
        failing: Arc::default(),
        lose_event_index: Arc::default(),
        clock: clock.clone(),
        rejected_write: Arc::default(),
        takeover: Arc::default(),
    };
    let mut webhooks = webhooks.store(store.clone()).clock(clock.clone());
    if !options.sender {
        webhooks = webhooks.without_sender();
    }
    let webhooks = (options.webhooks)(webhooks);
    let events = EventsExtension::builder()
        .log(MemoryLog::new(options.buffer))
        .webhooks(webhooks)
        .build();
    let gate = Arc::new(Gate::default());
    let filter_gate = Arc::clone(&gate);
    let filter =
        move |ctx: &Context, commit: Commit, args: &ByRepo| -> Result<Option<Commit>, BoxError> {
            filter_gate.seen.lock().unwrap().push(ctx.access_token());
            if filter_gate.revoked.load(Ordering::SeqCst) {
                return Err(EventError::forbidden("access revoked").into());
            }
            Ok((commit.repo == args.repo).then_some(commit))
        };
    let commits = events.filtered_event("commit", filter).unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events.clone())).await;
    Fixture {
        harness,
        events,
        commits,
        receiver,
        clock,
        store,
        gate,
        secret: fastmcp_events::new_webhook_secret(),
    }
}

impl<R> Fixture<R> {
    /// The params of a subscribe to repo `api` at `url`.
    pub(crate) fn params(&self, url: &str) -> Value {
        json!({
            "name": "commit",
            "arguments": { "repo": "api" },
            "delivery": { "mode": "webhook", "url": url, "secret": self.secret },
        })
    }

    pub(crate) async fn stop(self) {
        self.harness.stop().await;
    }
}

impl Fixture {
    /// Subscribes alice to repo `api` at the receiver's `/hook`, answers
    /// the challenge, and returns the result.
    pub(crate) async fn subscribe(&mut self) -> Value {
        let params = self.params(&self.receiver.url("/hook"));
        let answer = self
            .harness
            .call("events/subscribe", params, Some(token("alice")))
            .await;
        assert!(answer.get("error").is_none(), "{answer}");
        let challenge = self.receiver.next().await;
        assert_eq!(challenge.kind(), "verification");
        answer["result"].clone()
    }
}

impl<R> Fixture<R> {
    pub(crate) async fn emit(&self, n: u32) {
        let commit = Commit {
            repo: "api".to_owned(),
            n,
        };
        let event = Event::new(commit).id(format!("c{n}"));
        self.commits.emit_event(event).await.unwrap();
    }

    pub(crate) async fn deliver(&self) {
        self.events.deliver_webhooks().await.unwrap();
    }

    pub(crate) async fn stored(&self, key: &str) -> Option<Map<String, Value>> {
        self.store.inner.get(COLLECTION, key).await.unwrap()
    }

    pub(crate) async fn put(&self, key: &str, value: Value) {
        let Value::Object(value) = value else {
            unreachable!()
        };
        let ttl = Ttl::After(Duration::from_secs(3600));
        self.store
            .inner
            .put(COLLECTION, key, value, ttl)
            .await
            .unwrap();
    }

    pub(crate) async fn remove(&self, key: &str) {
        self.store.inner.delete(COLLECTION, key).await.unwrap();
    }
}
