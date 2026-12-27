//! The spans a server and a client record, read back from a `tracing`
//! layer that keeps each span's fields.

mod mount;
mod resolution;

use std::{
    collections::BTreeMap,
    fmt, io,
    sync::{Arc, Mutex},
};

use futures::{FutureExt, future::BoxFuture};
use rstest::rstest;
use serde_json::{Value, json};
use tracing::{Subscriber, field::Field, span};
use tracing_subscriber::{Layer, layer::SubscriberExt as _, registry::LookupSpan};

use super::{Failure, Hooks, Telemetry};
use crate::{
    Context, FastMCP, ServerHandle,
    client::{Client, ClientError},
    middleware::{self, Message, MessageNext, Middleware, Reply, RequestError},
    prompts::{Arguments, Prompt, serve::GetPrompt},
    protocol::{GetPromptRequestParams, JsonObject},
    resources::{Params, Resource},
    tools::{Tool, ToolError},
};

/// A span as it closed: its fields and its parent's `otel.name`.
#[derive(Clone, Debug, Default)]
struct Recorded {
    fields: BTreeMap<String, String>,
    parent: Option<String>,
}

impl Recorded {
    fn get(&self, field: &str) -> &str {
        self.fields.get(field).map_or("", String::as_str)
    }
}

/// Keeps the fields of each of fastmcp's spans, in the order they close.
#[derive(Clone, Default)]
struct Spans(Arc<Mutex<Vec<Recorded>>>);

impl Spans {
    fn capture() -> (Self, tracing::subscriber::DefaultGuard) {
        let spans = Self::default();
        let subscriber = tracing_subscriber::registry().with(spans.clone());
        (spans, tracing::subscriber::set_default(subscriber))
    }

    fn closed(&self) -> Vec<Recorded> {
        self.0.lock().unwrap().clone()
    }

    /// The span whose `otel.name` is `name`.
    fn named(&self, name: &str) -> Recorded {
        let spans = self.closed();
        let span = spans.into_iter().find(|s| s.get("otel.name") == name);
        span.unwrap_or_else(|| panic!("no span {name}: {:?}", self.closed()))
    }
}

struct Fields<'a>(&'a mut BTreeMap<String, String>);

impl tracing::field::Visit for Fields<'_> {
    fn record_str(&mut self, field: &Field, value: &str) {
        self.0.insert(field.name().to_owned(), value.to_owned());
    }

    fn record_debug(&mut self, field: &Field, value: &dyn fmt::Debug) {
        self.0.insert(field.name().to_owned(), format!("{value:?}"));
    }
}

impl<S: Subscriber + for<'a> LookupSpan<'a>> Layer<S> for Spans {
    fn on_new_span(
        &self,
        attrs: &span::Attributes<'_>,
        id: &span::Id,
        ctx: tracing_subscriber::layer::Context<'_, S>,
    ) {
        let span = ctx.span(id).unwrap();
        let mut recorded = Recorded::default();
        attrs.record(&mut Fields(&mut recorded.fields));
        let parent = span
            .parent()
            .and_then(|p| p.extensions().get::<Recorded>().cloned());
        recorded.parent = parent.map(|p| p.get("otel.name").to_owned());
        span.extensions_mut().insert(recorded);
    }

    fn on_record(
        &self,
        id: &span::Id,
        values: &span::Record<'_>,
        ctx: tracing_subscriber::layer::Context<'_, S>,
    ) {
        let span = ctx.span(id).unwrap();
        let mut extensions = span.extensions_mut();
        let recorded = extensions.get_mut::<Recorded>().unwrap();
        values.record(&mut Fields(&mut recorded.fields));
    }

    fn on_close(&self, id: span::Id, ctx: tracing_subscriber::layer::Context<'_, S>) {
        let span = ctx.span(&id).unwrap();
        let recorded = span.extensions_mut().remove::<Recorded>().unwrap();
        if span.metadata().target() == super::TARGET {
            self.0.lock().unwrap().push(recorded);
        }
    }
}

/// A [`Telemetry`] that writes down each call, and adds a `traceparent`
/// naming the method to a client's requests.
#[derive(Clone, Default)]
struct Calls(Arc<Mutex<Vec<String>>>);

impl Calls {
    fn seen(&self) -> Vec<String> {
        self.0.lock().unwrap().clone()
    }

    fn push(&self, call: String) {
        self.0.lock().unwrap().push(call);
    }
}

impl Telemetry for Calls {
    fn request_span(&self, _: &tracing::Span, ctx: &Context) {
        self.push(format!("request {}", ctx.method()));
    }

    fn renamed(&self, _: &tracing::Span, name: &str) {
        self.push(format!("renamed {name}"));
    }

    fn failed(&self, _: &tracing::Span, failure: &Failure) {
        self.push(format!("failed {} {}", failure.error_type, failure.message));
    }

    fn inject(&self, _: &tracing::Span, method: &str, meta: &mut JsonObject) {
        meta.insert("traceparent".to_owned(), json!(method));
    }
}

/// The server Python's telemetry tests use: a tool, a failing tool, a
/// resource, a template, and a prompt.
fn server() -> FastMCP {
    FastMCP::new("test-server")
        .tool(Tool::new("greet", |_: Context, _: JsonObject| async {
            "hi"
        }))
        .tool(Tool::new(
            "meta",
            |ctx: Context, _: JsonObject| async move {
                let traceparent = ctx.meta().get("traceparent").and_then(Value::as_str);
                traceparent.unwrap_or("").to_owned()
            },
        ))
        .tool(Tool::new(
            "failing_tool",
            |_: Context, _: JsonObject| async {
                Err::<String, ToolError>(io::Error::other("password=hunter2").into())
            },
        ))
        .resource(Resource::new("config://app", |_: Context, _: Params| async { "app" }).unwrap())
        .resource(
            Resource::new("users://{id}/profile", |_: Context, _: Params| async {
                "p"
            })
            .unwrap(),
        )
        .prompt(Prompt::new("greeting", |_: Context, _: Arguments| async {
            "hello"
        }))
}

#[tokio::test]
async fn a_request_span_has_the_request_attributes() {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server()).await.unwrap();

    client.list_tools().await.unwrap();
    client.close().await.unwrap();

    let span = spans.named("tools/list");
    let fields = [
        "otel.kind",
        "fastmcp.span.seam",
        "mcp.method.name",
        "fastmcp.server.name",
    ];
    let fields = fields.map(|field| span.get(field).to_owned());
    let more = [
        "mcp.protocol.version",
        "jsonrpc.request.id",
        "fastmcp.component.type",
    ];
    let more = more.map(|field| span.get(field).to_owned());
    assert_eq!(
        (fields, more, span.get("fastmcp.component.key")),
        (
            ["server", "true", "tools/list", "test-server"].map(str::to_owned),
            ["2026-07-28", "1", "tool"].map(str::to_owned),
            ""
        )
    );
}

#[tokio::test]
async fn a_rejected_list_cursor_marks_the_server_span_as_failed() {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server()).await.unwrap();
    let params = crate::protocol::PaginatedRequestParams::default().with_cursor(Some("%".into()));

    let error = client.peer().list_tools(Some(params)).await.unwrap_err();
    client.close().await.unwrap();

    let span = spans.named("tools/list");
    assert!(error.to_string().contains("-32602"));
    assert_eq!(span.get("rpc.response.status_code"), "-32602");
}

#[tokio::test]
async fn the_client_records_the_skill_requests_it_sends() {
    let (spans, _guard) = Spans::capture();
    let skill = crate::skills::Skill::new("a", "Sort bugs.", "").unwrap();
    let client = Client::connect(&server().skill(skill)).await.unwrap();

    client.list_skills().await.unwrap();
    client.get_skill("skill://a/SKILL.md").await.unwrap();
    client.close().await.unwrap();

    let methods: Vec<_> = spans
        .closed()
        .into_iter()
        .filter(|span| span.get("otel.kind") == "client")
        .map(|span| span.get("mcp.method.name").to_owned())
        .collect();
    assert_eq!(methods, ["skills/list", "skills/get"]);
}

struct PanicsOnFailure;

impl Telemetry for PanicsOnFailure {
    fn failed(&self, _: &tracing::Span, _: &Failure) {
        panic!("failure hook panicked");
    }
}

struct PanicsOnRequest;

impl Telemetry for PanicsOnRequest {
    fn request_span(&self, _: &tracing::Span, ctx: &Context) {
        assert_ne!(ctx.method(), "tools/list", "request hook panicked");
    }
}

#[tokio::test]
async fn a_panicking_request_hook_marks_the_span_with_the_internal_error() {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server().telemetry(PanicsOnRequest))
        .await
        .unwrap();

    let error = client.list_tools().await.unwrap_err();
    client.close().await.unwrap();

    assert!(error.to_string().contains("-32603"), "{error}");
    let span = spans.named("tools/list");
    assert_eq!(
        (span.get("error.type"), span.get("rpc.response.status_code")),
        ("-32603", "-32603")
    );
}

#[tokio::test]
async fn a_panicking_failure_hook_returns_an_internal_error() {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server().telemetry(PanicsOnFailure))
        .await
        .unwrap();

    let called = tokio::time::timeout(
        std::time::Duration::from_secs(1),
        client.call_tool("failing_tool", json!({})),
    )
    .await;
    client.close().await.unwrap();

    let error = called.expect("server must answer").unwrap_err();
    assert!(error.to_string().contains("-32603"), "{error}");
    let span = spans.named("tools/call failing_tool");
    assert_eq!(
        (span.get("error.type"), span.get("rpc.response.status_code")),
        ("-32603", "-32603")
    );
}

type Request = for<'a> fn(&'a Client) -> BoxFuture<'a, ()>;

fn call_greet(client: &Client) -> BoxFuture<'_, ()> {
    async { drop(client.call_tool("greet", json!({})).await.unwrap()) }.boxed()
}

fn read_config(client: &Client) -> BoxFuture<'_, ()> {
    async { drop(client.read_resource("config://app").await.unwrap()) }.boxed()
}

fn read_profile(client: &Client) -> BoxFuture<'_, ()> {
    async { drop(client.read_resource("users://123/profile").await.unwrap()) }.boxed()
}

fn read_missing(client: &Client) -> BoxFuture<'_, ()> {
    async { drop(client.read_resource("missing://x").await.unwrap_err()) }.boxed()
}

fn get_greeting(client: &Client) -> BoxFuture<'_, ()> {
    async { drop(client.get_prompt("greeting", json!({})).await.unwrap()) }.boxed()
}

fn get_missing(client: &Client) -> BoxFuture<'_, ()> {
    async { drop(client.get_prompt("nope", json!({})).await.unwrap_err()) }.boxed()
}

fn list_everything(client: &Client) -> BoxFuture<'_, ()> {
    async {
        client.list_resources().await.unwrap();
        client.list_resource_templates().await.unwrap();
        client.list_prompts().await.unwrap();
    }
    .boxed()
}

#[rstest]
#[case::tool(call_greet, "tools/call greet", ["tool", "tool:greet@", "LocalProvider", "greet", "execute_tool", "", ""])]
#[case::resource(read_config, "resources/read", ["resource", "resource:config://app@", "LocalProvider", "", "", "", "config://app"])]
#[case::template(read_profile, "resources/read", ["resource_template", "template:users://{id}/profile@", "LocalProvider", "", "", "", "users://123/profile"])]
#[case::missing_resource(read_missing, "resources/read", ["resource", "missing://x", "", "", "", "", "missing://x"])]
#[case::prompt(get_greeting, "prompts/get greeting", ["prompt", "prompt:greeting@", "LocalProvider", "", "", "greeting", ""])]
#[case::missing_prompt(get_missing, "prompts/get nope", ["prompt", "nope", "", "", "", "nope", ""])]
#[case::resources(list_everything, "resources/list", ["resource", "", "", "", "", "", ""])]
#[case::templates(list_everything, "resources/templates/list", ["resource_template", "", "", "", "", "", ""])]
#[case::prompts(list_everything, "prompts/list", ["prompt", "", "", "", "", "", ""])]
#[tokio::test]
async fn a_request_span_is_renamed_after_its_component(
    #[case] request: Request,
    #[case] name: &str,
    #[case] want: [&str; 7],
) {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server()).await.unwrap();

    request(&client).await;
    client.close().await.unwrap();

    let span = spans.named(name);
    let fields = [
        "fastmcp.component.type",
        "fastmcp.component.key",
        "fastmcp.provider.type",
        "gen_ai.tool.name",
        "gen_ai.operation.name",
        "gen_ai.prompt.name",
        "mcp.resource.uri",
    ];
    assert_eq!(fields.map(|field| span.get(field)), want);
}

#[rstest]
#[case::unknown_tool("nope", false, ["-32602", "-32602", "error", "unknown tool: nope"])]
#[case::failing_tool("failing_tool", false, ["tool_error", "", "error", "password=hunter2"])]
#[case::masked_tool("failing_tool", true, ["tool_error", "", "error", "Error calling tool 'failing_tool'"])]
#[tokio::test]
async fn a_failed_request_records_what_the_client_receives(
    #[case] tool: &str,
    #[case] mask: bool,
    #[case] want: [&str; 4],
) {
    let (spans, _guard) = Spans::capture();
    let calls = Calls::default();
    let mcp = server().mask_error_details(mask).telemetry(calls.clone());
    let client = Client::connect(&mcp).await.unwrap();

    let _ = client.call_tool(tool, json!({})).await.unwrap_err();
    client.close().await.unwrap();

    let span = spans.named(&format!("tools/call {tool}"));
    let fields = ["error.type", "rpc.response.status_code", "otel.status_code"];
    let mut got = fields.map(|field| span.get(field)).to_vec();
    got.push(span.get("otel.status_description"));
    assert_eq!(
        (got, calls.seen().last().cloned()),
        (
            want.to_vec(),
            Some(format!("failed {} {}", want[0], want[3]))
        )
    );
}

/// A middleware that panics on every request.
struct Panics;

impl Middleware for Panics {
    async fn on_list_tools(
        &self,
        _: Context,
        _: middleware::Next<(), Vec<crate::protocol::Tool>>,
    ) -> Result<Vec<crate::protocol::Tool>, RequestError> {
        panic!("middleware exploded");
    }
}

#[tokio::test]
async fn a_panic_is_recorded_as_the_internal_error_the_client_receives() {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server().middleware(Panics)).await.unwrap();

    let _ = client.list_tools().await.unwrap_err();
    client.close().await.unwrap();

    let span = spans.named("tools/list");
    assert_eq!(
        [span.get("error.type"), span.get("otel.status_description")],
        ["-32603", "the server panicked while answering the request"]
    );
}

/// A middleware that runs the rest of each request in a span of its own.
struct OwnSpan;

impl Middleware for OwnSpan {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let span =
            tracing::info_span!(target: "fastmcp::telemetry", "request", otel.name = "middleware");
        tracing::Instrument::instrument(next.run(message), span).await
    }
}

/// The `otel.name` and `otel.kind` of each server-side span of a request
/// for `method`, in the order they closed.
fn spans_of(spans: &Spans, method: &str) -> Vec<(String, String)> {
    let closed = spans.closed().into_iter();
    let server_side =
        closed.filter(|s| s.get("mcp.method.name") == method && s.get("otel.kind") != "client");
    server_side
        .map(|s| (s.get("otel.name").to_owned(), s.get("otel.kind").to_owned()))
        .collect()
}

#[tokio::test]
async fn a_middlewares_own_span_leaves_the_request_one_span() {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server().middleware(OwnSpan))
        .await
        .unwrap();

    client.call_tool("greet", json!({})).await.unwrap();
    client.close().await.unwrap();

    let greet = ("tools/call greet".to_owned(), "server".to_owned());
    assert_eq!(spans_of(&spans, "tools/call"), [greet]);
}

/// Gives up on a tool call that has not finished by its first poll, as a
/// timeout that has run out does, and calls it again.
struct Retries;

impl Middleware for Retries {
    async fn on_call_tool(
        &self,
        params: crate::protocol::CallToolRequestParams,
        ctx: Context,
        next: middleware::Next<
            crate::protocol::CallToolRequestParams,
            crate::protocol::CallToolResponse,
        >,
    ) -> Result<crate::protocol::CallToolResponse, RequestError> {
        let first = next.run(params.clone(), ctx.clone());
        let first = tokio::time::timeout(std::time::Duration::ZERO, first).await;
        drop(first);
        next.run(params, ctx).await
    }
}

/// A tool that never answers its first call, and answers every other.
fn flaky() -> Tool {
    let calls = Arc::new(std::sync::atomic::AtomicUsize::new(0));
    Tool::new("flaky", move |_: Context, _: JsonObject| {
        let first = calls.fetch_add(1, std::sync::atomic::Ordering::Relaxed) == 0;
        async move {
            if first {
                std::future::pending::<()>().await;
            }
            "ok"
        }
    })
}

#[tokio::test]
async fn a_retry_after_a_dropped_route_renames_the_request_span_again() {
    let (spans, _guard) = Spans::capture();
    let mcp = server().tool(flaky()).middleware(Retries);
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool("flaky", json!({})).await.unwrap();
    client.close().await.unwrap();

    let flaky = ("tools/call flaky".to_owned(), "server".to_owned());
    assert_eq!(spans_of(&spans, "tools/call"), [flaky]);
}

/// Runs two attempts of the same request concurrently.
struct Concurrent;

impl Middleware for Concurrent {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let first = next.run(message.clone());
        let second = next.run(message);
        let (reply, _) = tokio::try_join!(first, second)?;
        Ok(reply)
    }
}

#[tokio::test]
async fn concurrent_attempts_of_one_request_share_its_server_span() {
    let (spans, _guard) = Spans::capture();
    let tool = Tool::new("yielding", |_: Context, _: JsonObject| async {
        tokio::task::yield_now().await;
        "ok"
    });
    let mcp = FastMCP::new("test").tool(tool).middleware(Concurrent);
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool("yielding", json!({})).await.unwrap();
    client.close().await.unwrap();

    let call = ("tools/call yielding".to_owned(), "server".to_owned());
    assert_eq!(spans_of(&spans, "tools/call"), [call]);
}

#[tokio::test]
async fn a_route_outside_any_request_records_a_server_span() {
    let (spans, _guard) = Spans::capture();
    let server = server().handle();
    let snapshot = json!({"requestId": 1, "method": "tools/call", "meta": {}, "httpHeaders": null, "accessToken": null});
    let ctx = Context::detached(
        &server,
        serde_json::from_value(snapshot).unwrap(),
        (),
        crate::CancellationToken::new(),
    )
    .unwrap();

    let call = crate::tools::serve::CallTool(crate::protocol::CallToolRequestParams::new("greet"));
    middleware::run(&server, call, ctx).await.unwrap();

    let greet = ("tools/call greet".to_owned(), "server".to_owned());
    assert_eq!(spans_of(&spans, "tools/call"), [greet]);
}

/// A tool that gets the prompt `greeting` from `server` through its
/// middleware, inside the call.
fn asks(name: &'static str, server: ServerHandle) -> Tool {
    Tool::new(name, move |ctx: Context, _: JsonObject| {
        let server = server.clone();
        async move {
            let params = GetPromptRequestParams::new("greeting");
            let prompt = middleware::run(&server, GetPrompt(params), ctx).await;
            prompt.map(drop).map_err(|e| ToolError::new(e.to_string()))
        }
    })
}

#[tokio::test]
async fn a_request_inside_a_request_records_an_internal_span() {
    let (spans, _guard) = Spans::capture();
    let mcp = server();
    let mcp = mcp.clone().tool(asks("asks", mcp.handle()));
    let client = Client::connect(&mcp).await.unwrap();

    client.call_tool("asks", json!({})).await.unwrap();
    client.close().await.unwrap();

    let inner = spans.named("prompts/get greeting");
    assert_eq!(
        (
            inner.get("otel.kind"),
            inner.parent.as_deref(),
            inner.get("gen_ai.prompt.name")
        ),
        ("internal", Some("tools/call asks"), "greeting")
    );
}

/// A tool that gets the prompt `leak` through the middleware of `server`,
/// a server that masks error details when `masks` is set, inside the call.
fn asks_vault(masks: bool) -> Tool {
    let vault = FastMCP::new("vault").mask_error_details(masks).handle();
    Tool::new("asks", move |ctx: Context, _: JsonObject| {
        let vault = vault.clone();
        async move {
            let params = GetPromptRequestParams::new("leak");
            let prompt = middleware::run(&vault, GetPrompt(params), ctx).await;
            prompt.map(drop).map_err(|e| ToolError::new(e.to_string()))
        }
    })
}

#[rstest]
#[case::owner_masks(false, true, "Error rendering prompt 'leak'")]
#[case::only_the_caller_masks(true, false, "password=hunter2")]
#[tokio::test]
async fn an_internal_span_records_the_error_as_its_own_server_shows_it(
    #[case] caller_masks: bool,
    #[case] owner_masks: bool,
    #[case] want: &str,
) {
    let (spans, _guard) = Spans::capture();
    let mcp = server()
        .mask_error_details(caller_masks)
        .tool(asks_vault(owner_masks));
    let mcp = mcp.prompt(Prompt::new("leak", |_: Context, _: Arguments| async {
        Err::<String, crate::prompts::PromptError>(io::Error::other("password=hunter2").into())
    }));
    let client = Client::connect(&mcp).await.unwrap();

    let _ = client.call_tool("asks", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    let inner = spans.named("prompts/get leak");
    let shown = [
        "fastmcp.server.name",
        "otel.kind",
        "error.type",
        "otel.status_description",
    ];
    assert_eq!(
        shown.map(|field| inner.get(field)),
        ["vault", "internal", "-32603", want]
    );
}

/// An extension whose interceptor panics on a call to the tool `boom`.
struct Explodes;

impl crate::extension::ServerExtension for Explodes {
    fn identifier(&self) -> &'static str {
        "test.example/explodes"
    }

    async fn intercept_tool_call(
        &self,
        params: crate::protocol::CallToolRequestParams,
        ctx: Context,
        next: crate::extension::ToolCallNext,
    ) -> Result<crate::protocol::CallToolResponse, RequestError> {
        assert!(params.name != "boom", "interceptor exploded");
        next.run(params, ctx).await
    }
}

#[tokio::test]
async fn a_panic_inside_a_request_ends_its_internal_span_as_an_internal_error() {
    let (spans, _guard) = Spans::capture();
    let mcp = server().extension(Explodes);
    let handle = mcp.handle();
    let mcp = mcp.tool(Tool::new(
        "calls_boom",
        move |ctx: Context, _: JsonObject| {
            let handle = handle.clone();
            async move {
                let params = crate::protocol::CallToolRequestParams::new("boom");
                let call = middleware::run(&handle, crate::tools::serve::CallTool(params), ctx);
                call.await
                    .map(drop)
                    .map_err(|e| ToolError::new(e.to_string()))
            }
        },
    ));
    let client = Client::connect(&mcp).await.unwrap();

    let _ = client.call_tool("calls_boom", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    let inner = spans.named("tools/call boom");
    assert_eq!(
        [
            inner.get("otel.kind"),
            inner.get("error.type"),
            inner.get("otel.status_description")
        ],
        [
            "internal",
            "-32603",
            "the server panicked while answering the request"
        ]
    );
}

#[tokio::test]
async fn the_hooks_see_each_request_and_its_rename() {
    let (_spans, _guard) = Spans::capture();
    let calls = Calls::default();
    let client = Client::connect(&server().telemetry(calls.clone()))
        .await
        .unwrap();

    client.call_tool("greet", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        calls.seen(),
        [
            "request server/discover",
            "request tools/call",
            "renamed tools/call greet"
        ]
    );
}

#[rstest]
#[case::call("tools/call meta", "tools/call")]
#[tokio::test]
async fn a_client_records_its_call_and_sends_what_its_hooks_inject(
    #[case] name: &str,
    #[case] injected: &str,
) {
    let (spans, _guard) = Spans::capture();
    let client = Client::builder().telemetry(Calls::default());
    let client = client.connect(&server()).await.unwrap();

    let seen = client.call_tool("meta", json!({})).await.unwrap();
    client.close().await.unwrap();

    let span = spans
        .closed()
        .into_iter()
        .find(|s| s.get("otel.kind") == "client");
    let span = span.unwrap();
    assert_eq!(
        (
            span.get("otel.name"),
            span.get("gen_ai.tool.name"),
            seen.text().map(str::to_owned)
        ),
        (name, "meta", Some(injected.to_owned()))
    );
}

fn client_reads(client: &Client) -> BoxFuture<'_, ()> {
    async {
        client.read_resource("config://app").await.unwrap();
        client.get_prompt("greeting", json!({})).await.unwrap();
        client.list_tools().await.unwrap();
        list_everything(client).await;
    }
    .boxed()
}

#[rstest]
#[case::read("resources/read", ["resources/read", "config://app", "config://app", ""])]
#[case::get("prompts/get greeting", ["prompts/get", "greeting", "", "greeting"])]
#[case::list("tools/list", ["tools/list", "", "", ""])]
#[case::templates("resources/templates/list", ["resources/templates/list", "", "", ""])]
#[tokio::test]
async fn a_client_span_has_the_request_attributes(#[case] name: &str, #[case] want: [&str; 4]) {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server()).await.unwrap();

    client_reads(&client).await;
    client.close().await.unwrap();

    let span = spans
        .closed()
        .into_iter()
        .find(|s| s.get("otel.kind") == "client" && s.get("otel.name") == name);
    let span = span.unwrap();
    let fields = [
        "mcp.method.name",
        "fastmcp.component.key",
        "mcp.resource.uri",
        "gen_ai.prompt.name",
    ];
    assert_eq!(fields.map(|field| span.get(field)), want);
}

fn unknown_tool(client: &Client) -> BoxFuture<'_, Result<(), ClientError>> {
    async { client.call_tool("nope", json!({})).await.map(drop) }.boxed()
}

fn failing_tool(client: &Client) -> BoxFuture<'_, Result<(), ClientError>> {
    async { client.call_tool("failing_tool", json!({})).await.map(drop) }.boxed()
}

fn arguments_not_an_object(client: &Client) -> BoxFuture<'_, Result<(), ClientError>> {
    async { client.call_tool("greet", json!(1)).await.map(drop) }.boxed()
}

type Failing = for<'a> fn(&'a Client) -> BoxFuture<'a, Result<(), ClientError>>;

#[rstest]
#[case::protocol(unknown_tool, "tools/call nope", ["-32602", "-32602", "unknown tool: nope"])]
#[case::tool_error(failing_tool, "tools/call failing_tool", ["tool_error", "", "password=hunter2"])]
#[case::other(arguments_not_an_object, "tools/call greet", ["ClientError::Decode", "", "invalid type: integer `1`, expected a map"])]
#[tokio::test]
async fn a_client_span_records_how_its_request_failed(
    #[case] request: Failing,
    #[case] name: &str,
    #[case] want: [&str; 3],
) {
    let (spans, _guard) = Spans::capture();
    let client = Client::connect(&server()).await.unwrap();

    let _ = request(&client).await.unwrap_err();
    client.close().await.unwrap();

    let span = spans
        .closed()
        .into_iter()
        .find(|s| s.get("otel.kind") == "client" && s.get("otel.name") == name);
    let span = span.unwrap();
    let fields = [
        "error.type",
        "rpc.response.status_code",
        "otel.status_description",
    ];
    assert_eq!(fields.map(|field| span.get(field)), want);
}

/// A hook that implements nothing.
struct Silent;

impl Telemetry for Silent {}

#[test]
fn the_default_hooks_do_nothing() {
    let span = tracing::Span::none();
    let mcp = FastMCP::new("s");
    let snapshot = json!({"requestId": 1, "method": "tools/list", "meta": {}, "httpHeaders": null, "accessToken": null});
    let snapshot = serde_json::from_value(snapshot).unwrap();
    let ctx = Context::detached(&mcp.handle(), snapshot, (), crate::CancellationToken::new());
    let ctx = ctx.unwrap();
    let mut meta = JsonObject::new();

    Silent.request_span(&span, &ctx);
    Silent.renamed(&span, "n");
    Silent.failed(&span, &Failure::new("t", "m"));
    Silent.inject(&span, "tools/call", &mut meta);

    assert_eq!(
        (
            meta.len(),
            format!("{:?}", Hooks::default()),
            ctx.http_version()
        ),
        (0, "Hooks { len: 0 }".to_owned(), None)
    );
}

/// A token with `subject`, for the client `client`, with `scopes`.
fn token(subject: Option<&str>, client: &str, scopes: &[&str]) -> crate::AccessToken {
    let scopes = scopes.iter().map(|scope| (*scope).to_owned());
    let mut token = crate::AccessToken::new("t", client, scopes);
    token.subject = subject.map(str::to_owned);
    token
}

/// Lists the tools over HTTP, with the request ID `id` and `token` in the
/// request's extensions, as the authentication layer leaves it.
async fn list_over_http(id: Value, token: Option<crate::AccessToken>) {
    use tower::ServiceExt as _;
    let meta = json!({
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
        "io.modelcontextprotocol/clientCapabilities": {},
    });
    let body =
        json!({"jsonrpc": "2.0", "id": id, "method": "tools/list", "params": {"_meta": meta}});
    let mut request = http::Request::post("/mcp")
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/list")
        .body(axum::body::Body::from(body.to_string()))
        .unwrap();
    if let Some(token) = token {
        request.extensions_mut().insert(token);
    }
    let service = server().http_service().unwrap();
    let response = service.oneshot(request).await.unwrap();
    let _ = axum::body::to_bytes(axum::body::Body::new(response.into_body()), usize::MAX).await;
}

#[rstest]
#[case::no_token(json!(7), None, ["7", "", ""])]
#[case::subject(json!("seven"), Some(token(Some("ada"), "app", &["read", "write"])), ["seven", "ada", "read write"])]
#[case::client(json!(7), Some(token(None, "app", &[])), ["7", "app", ""])]
#[case::empty_subject(json!(7), Some(token(Some(""), "app", &[])), ["7", "app", ""])]
#[case::nobody(json!(7), Some(token(None, "", &[])), ["7", "", ""])]
#[tokio::test]
async fn a_request_over_http_records_its_transport_and_user(
    #[case] id: Value,
    #[case] token: Option<crate::AccessToken>,
    #[case] want: [&str; 3],
) {
    let (spans, _guard) = Spans::capture();

    list_over_http(id, token).await;

    let span = spans.named("tools/list");
    let network = [
        "network.transport",
        "network.protocol.name",
        "network.protocol.version",
    ];
    let user = ["jsonrpc.request.id", "enduser.id", "enduser.scope"];
    assert_eq!(
        (
            network.map(|field| span.get(field)),
            user.map(|field| span.get(field))
        ),
        (["tcp", "http", "1.1"], want)
    );
}

#[rstest]
#[case::http_09(http::Version::HTTP_09, "0.9")]
#[case::http_10(http::Version::HTTP_10, "1.0")]
#[case::http_11(http::Version::HTTP_11, "1.1")]
#[case::http_2(http::Version::HTTP_2, "2")]
#[case::http_3(http::Version::HTTP_3, "3")]
fn an_http_version_is_written_as_opentelemetry_writes_it(
    #[case] version: http::Version,
    #[case] want: &str,
) {
    assert_eq!(super::server::protocol_version(version), want);
}

/// Gives up on a tool call that has not finished by its first poll, as a
/// timeout that has run out does.
struct TimesOut;

impl Middleware for TimesOut {
    async fn on_call_tool(
        &self,
        params: crate::protocol::CallToolRequestParams,
        ctx: Context,
        next: middleware::Next<
            crate::protocol::CallToolRequestParams,
            crate::protocol::CallToolResponse,
        >,
    ) -> Result<crate::protocol::CallToolResponse, RequestError> {
        let call = tokio::time::timeout(std::time::Duration::ZERO, next.run(params, ctx));
        call.await
            .map_err(|_| crate::ProtocolError::internal("the tool timed out"))?
    }
}

#[tokio::test]
async fn a_request_a_middleware_times_out_ends_its_span_as_an_error() {
    let (spans, _guard) = Spans::capture();
    let hangs = Tool::new("hangs", |_: Context, _: JsonObject| {
        std::future::pending::<String>()
    });
    let client = Client::connect(&server().tool(hangs).middleware(TimesOut))
        .await
        .unwrap();

    let _ = client.call_tool("hangs", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    let span = spans.named("tools/call hangs");
    let fields = ["otel.status_code", "error.type", "otel.status_description"];
    assert_eq!(
        fields.map(|field| span.get(field)),
        ["error", "-32603", "the tool timed out"]
    );
}

/// A tool that calls the tool `failing_tool` of `server` through its
/// middleware, inside the call.
fn calls_failing(server: ServerHandle) -> Tool {
    Tool::new("calls_failing", move |ctx: Context, _: JsonObject| {
        let server = server.clone();
        async move {
            let params = crate::protocol::CallToolRequestParams::new("failing_tool");
            let call = middleware::run(&server, crate::tools::serve::CallTool(params), ctx);
            call.await
                .map(drop)
                .map_err(|e| ToolError::new(e.to_string()))
        }
    })
}

#[tokio::test]
async fn a_tool_that_fails_inside_a_request_ends_its_internal_span_as_a_tool_error() {
    let (spans, _guard) = Spans::capture();
    let inner = server().mask_error_details(true).handle();
    let client = Client::connect(&server().tool(calls_failing(inner)))
        .await
        .unwrap();

    let _ = client
        .call_tool("calls_failing", json!({}))
        .await
        .unwrap_err();
    client.close().await.unwrap();

    let span = spans.named("tools/call failing_tool");
    let fields = ["otel.kind", "error.type", "otel.status_description"];
    let masked = "Error calling tool 'failing_tool'";
    assert_eq!(
        fields.map(|field| span.get(field)),
        ["internal", "tool_error", masked]
    );
}
