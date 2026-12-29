//! fastmcp's spans as OpenTelemetry exports them, through
//! [`Telemetry::layer`] and an in-memory exporter.

#![expect(
    clippy::unwrap_used,
    clippy::panic,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::io;

use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
    protocol::JsonObject,
    tools::{Tool, ToolError},
};
use fastmcp_otel::{Mode, SCOPE, Telemetry};
use opentelemetry::{
    KeyValue,
    trace::{SpanKind, Status, TracerProvider as _},
};
use opentelemetry_sdk::trace::{InMemorySpanExporter, SdkTracerProvider, SpanData};
use serde_json::{Value, json};
use tracing_subscriber::layer::SubscriberExt as _;

/// Spans exported while the guard lives, on this thread.
struct Recording {
    exporter: InMemorySpanExporter,
    _guard: tracing::subscriber::DefaultGuard,
}

impl Recording {
    fn start(telemetry: Telemetry) -> Self {
        let exporter = InMemorySpanExporter::default();
        let provider = SdkTracerProvider::builder()
            .with_simple_exporter(exporter.clone())
            .build();
        let layer = telemetry.layer(provider.tracer(SCOPE));
        let guard = tracing::subscriber::set_default(tracing_subscriber::registry().with(layer));
        Self {
            exporter,
            _guard: guard,
        }
    }

    fn spans(&self) -> Vec<SpanData> {
        self.exporter.get_finished_spans().unwrap()
    }

    fn named(&self, name: &str, kind: &SpanKind) -> SpanData {
        let spans = self.spans().into_iter();
        let mut matching = spans.filter(|span| span.name == name && span.span_kind == *kind);
        matching
            .next()
            .unwrap_or_else(|| panic!("no {kind:?} span {name}"))
    }
}

/// A server with a tool that answers, one that fails with a secret, and one
/// that returns the `traceparent` its request carried.
fn server() -> FastMCP {
    FastMCP::new("test-server")
        .tool(Tool::new("greet", |_: Context, _: JsonObject| async {
            "hi"
        }))
        .tool(Tool::new(
            "failing_tool",
            |_: Context, _: JsonObject| async {
                Err::<String, ToolError>(io::Error::other("password=hunter2").into())
            },
        ))
        .tool(Tool::new(
            "traceparent",
            |ctx: Context, _: JsonObject| async move {
                let traceparent = ctx.meta().get("traceparent").and_then(Value::as_str);
                traceparent.unwrap_or("").to_owned()
            },
        ))
}

async fn connect(mcp: &FastMCP, telemetry: Telemetry) -> Client {
    let mcp = mcp.clone().telemetry(telemetry);
    Client::builder()
        .telemetry(telemetry)
        .connect(&mcp)
        .await
        .unwrap()
}

#[tokio::test]
async fn a_client_span_parents_the_servers_span_and_both_are_named_for_the_tool() {
    let recording = Recording::start(Telemetry::default());
    let client = connect(&server(), Telemetry::default()).await;

    client.call_tool("greet", json!({})).await.unwrap();
    client.close().await.unwrap();

    let client_span = recording.named("tools/call greet", &SpanKind::Client);
    let server_span = recording.named("tools/call greet", &SpanKind::Server);
    assert_eq!(
        (
            server_span.span_context.trace_id(),
            server_span.parent_span_id,
            server_span.instrumentation_scope.name().to_owned()
        ),
        (
            client_span.span_context.trace_id(),
            client_span.span_context.span_id(),
            SCOPE.to_owned()
        )
    );
}

#[tokio::test]
async fn a_skill_get_and_each_list_page_carry_their_client_span() {
    let recording = Recording::start(Telemetry::default());
    let server = server()
        .skill(fastmcp::skills::Skill::new("a", "First skill.", "").unwrap())
        .skill(fastmcp::skills::Skill::new("b", "Second skill.", "").unwrap())
        .list_page_size(1);
    let client = connect(&server, Telemetry::default()).await;

    client.list_skills().await.unwrap();
    client.get_skill("skill://a/SKILL.md").await.unwrap();
    client.close().await.unwrap();

    let spans = recording.spans();
    let mut linked: Vec<_> = spans
        .iter()
        .filter(|s| s.span_kind == SpanKind::Server && s.name.starts_with("skills/"))
        .map(|server| {
            let parent = spans
                .iter()
                .find(|s| s.span_context.span_id() == server.parent_span_id)
                .unwrap();
            (
                server.name.as_ref(),
                parent.name.as_ref(),
                &parent.span_kind,
            )
        })
        .collect();
    linked.sort_by_key(|s| s.0);
    assert_eq!(
        linked,
        [
            ("skills/get", "skills/get", &SpanKind::Client),
            ("skills/list", "skills/list", &SpanKind::Client),
            ("skills/list", "skills/list", &SpanKind::Client),
        ]
    );
    let get = recording.named("skills/get", &SpanKind::Client);
    assert!(
        get.attributes
            .contains(&KeyValue::new("mcp.resource.uri", "skill://a/SKILL.md"))
    );
}

/// Opens a span that the OpenTelemetry layer filters out.
struct FilteredSpan;

impl Middleware for FilteredSpan {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let span = tracing::info_span!(target: "rmcp", "middleware");
        tracing::Instrument::instrument(next.run(message), span).await
    }
}

#[tokio::test]
async fn a_filtered_middleware_span_preserves_one_server_span_for_the_call() {
    let recording = Recording::start(Telemetry::default());
    let client = connect(&server().middleware(FilteredSpan), Telemetry::default()).await;

    client.call_tool("greet", json!({})).await.unwrap();
    client.close().await.unwrap();

    let calls: Vec<_> = recording
        .spans()
        .into_iter()
        .filter(|s| s.span_kind == SpanKind::Server && s.name.starts_with("tools/call"))
        .map(|s| s.name.into_owned())
        .collect();
    assert_eq!(calls, ["tools/call greet"]);
}

#[tokio::test]
async fn a_failed_call_ends_its_spans_as_errors_with_an_exception_event() {
    let recording = Recording::start(Telemetry::default());
    let client = connect(&server().mask_error_details(true), Telemetry::default()).await;

    let _ = client
        .call_tool("failing_tool", json!({}))
        .await
        .unwrap_err();
    client.close().await.unwrap();

    let server_span = recording.named("tools/call failing_tool", &SpanKind::Server);
    let client_span = recording.named("tools/call failing_tool", &SpanKind::Client);
    let masked = "Error calling tool 'failing_tool'";
    let events: Vec<_> = server_span
        .events
        .iter()
        .map(|e| (e.name.to_string(), e.attributes.clone()))
        .collect();
    assert_eq!(
        (
            server_span.status,
            events,
            client_span.status,
            client_span.events.len()
        ),
        (
            Status::error(masked),
            vec![(
                "exception".to_owned(),
                vec![
                    KeyValue::new("exception.type", "tool_error"),
                    KeyValue::new("exception.message", masked)
                ]
            )],
            Status::error(masked),
            0
        )
    );
}

#[tokio::test]
async fn no_span_holds_a_secret_that_the_server_masks() {
    let recording = Recording::start(Telemetry::default());
    let client = connect(&server().mask_error_details(true), Telemetry::default()).await;

    let _ = client
        .call_tool("failing_tool", json!({}))
        .await
        .unwrap_err();
    client.close().await.unwrap();

    let exported = format!("{:?}", recording.spans());
    assert!(!exported.contains("hunter2"), "{exported}");
}

#[tokio::test]
async fn a_nested_mount_exports_its_delegation_exception() {
    let recording = Recording::start(Telemetry::default());
    let middle = FastMCP::new("middle").mount(&server(), Some("inner"));
    let outer = FastMCP::new("outer").mount(&middle, Some("middle"));
    let client = connect(&outer, Telemetry::default()).await;

    let _ = client
        .call_tool("middle_inner_failing_tool", json!({}))
        .await
        .unwrap_err();
    client.close().await.unwrap();

    let inner = recording.named("delegate failing_tool", &SpanKind::Internal);
    let events: Vec<_> = inner
        .events
        .iter()
        .map(|event| event.name.as_ref())
        .collect();
    assert_eq!(events, ["exception"]);
}

#[tokio::test]
async fn a_completed_request_exports_even_when_application_code_keeps_its_context() {
    let recording = Recording::start(Telemetry::default());
    let (sender, mut contexts) = tokio::sync::mpsc::unbounded_channel();
    let tool = Tool::new("retain", move |ctx: Context, _: JsonObject| {
        sender.send(ctx).unwrap();
        async { "done" }
    });
    let client = connect(&server().tool(tool), Telemetry::default()).await;

    client.call_tool("retain", json!({})).await.unwrap();
    let context = contexts.try_recv().unwrap();
    client.close().await.unwrap();

    let exported = recording
        .spans()
        .into_iter()
        .any(|span| span.name == "tools/call retain" && span.span_kind == SpanKind::Server);
    drop(context);
    assert!(exported);
}

struct KeepContinuation(tokio::sync::mpsc::UnboundedSender<MessageNext>);

impl Middleware for KeepContinuation {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        self.0.send(next.clone()).unwrap();
        next.run(message).await
    }
}

#[tokio::test]
async fn a_completed_request_exports_while_middleware_keeps_its_continuation() {
    let recording = Recording::start(Telemetry::default());
    let (sender, continuations) = tokio::sync::mpsc::unbounded_channel();
    let mcp = server().middleware(KeepContinuation(sender));
    let client = connect(&mcp, Telemetry::default()).await;

    client.call_tool("greet", json!({})).await.unwrap();
    client.close().await.unwrap();

    let exported = || {
        recording
            .spans()
            .into_iter()
            .any(|span| span.name == "tools/call greet" && span.span_kind == SpanKind::Server)
    };
    let before_drop = exported();
    drop(continuations);
    assert_eq!((before_drop, exported()), (true, true));
}

#[rstest::rstest]
#[case::native(Mode::Native, true, true)]
#[case::propagation_only(Mode::PropagationOnly, false, true)]
#[case::off(Mode::Off, false, false)]
#[tokio::test]
async fn the_mode_decides_what_is_recorded_and_sent(
    #[case] mode: Mode,
    #[case] recorded: bool,
    #[case] sent: bool,
) {
    let recording = Recording::start(Telemetry::new(mode));
    let client = connect(&server(), Telemetry::new(mode)).await;

    let caller = tracing::info_span!("caller");
    let call = tracing::Instrument::instrument(client.call_tool("traceparent", json!({})), caller);
    let traceparent = call.await.unwrap().text().unwrap().to_owned();
    client.close().await.unwrap();

    let fastmcp_spans = recording
        .spans()
        .iter()
        .filter(|s| s.name.starts_with("tools/"))
        .count();
    assert_eq!(
        (fastmcp_spans > 0, !traceparent.is_empty()),
        (recorded, sent)
    );
}

/// A tool that records a span of its own while it runs.
fn traced_handler() -> Tool {
    Tool::new("handler", |_: Context, _: JsonObject| async {
        let _entered = tracing::info_span!("handler").entered();
        "done"
    })
}

#[tokio::test]
async fn under_propagation_only_a_handlers_span_continues_the_callers_trace() {
    let telemetry = Telemetry::new(Mode::PropagationOnly);
    let recording = Recording::start(telemetry);
    let client = connect(&server().tool(traced_handler()), telemetry).await;

    let caller = tracing::info_span!("caller");
    let call = tracing::Instrument::instrument(client.call_tool("handler", json!({})), caller);
    call.await.unwrap();
    client.close().await.unwrap();

    let caller = recording.named("caller", &SpanKind::Internal);
    let handler = recording.named("handler", &SpanKind::Internal);
    assert_eq!(
        (handler.span_context.trace_id(), handler.parent_span_id),
        (
            caller.span_context.trace_id(),
            caller.span_context.span_id()
        )
    );
}

/// A tool that logs as fastmcp, rmcp, and its own crate would.
fn logging() -> Tool {
    Tool::new("logging", |_: Context, _: JsonObject| async {
        tracing::warn!(target: "fastmcp::providers::mount", error = "password=hunter2", "fastmcp's");
        tracing::warn!(target: "rmcp::service", "rmcp's");
        tracing::info!(target: "fastmcp_weather", "a crate named like fastmcp's");
        tracing::info!("the server's own");
        "logged"
    })
}

#[tokio::test]
async fn a_span_has_the_servers_log_events_but_not_fastmcps_or_rmcps() {
    let recording = Recording::start(Telemetry::default());
    let client = connect(&server().tool(logging()), Telemetry::default()).await;

    client.call_tool("logging", json!({})).await.unwrap();
    client.close().await.unwrap();

    let span = recording.named("tools/call logging", &SpanKind::Server);
    let events: Vec<_> = span.events.iter().map(|e| e.name.to_string()).collect();
    assert_eq!(events, ["a crate named like fastmcp's", "the server's own"]);
}

const TRACEPARENT: &str = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01";

/// A context whose `_meta` carries [`TRACEPARENT`], with HTTP headers when
/// `over_http` is set.
fn context_with_traceparent(over_http: bool) -> Context {
    let headers = over_http.then(|| json!([["host", "localhost"]]));
    let snapshot = json!({
        "requestId": 1,
        "method": "tools/call",
        "meta": {"traceparent": TRACEPARENT, "tracestate": "k=v"},
        "httpHeaders": headers,
        "accessToken": null,
    });
    let snapshot = serde_json::from_value(snapshot).unwrap();
    let server = FastMCP::new("s").handle();
    Context::detached(&server, snapshot, (), fastmcp::CancellationToken::new()).unwrap()
}

#[rstest::rstest]
#[case::http(true, vec![KeyValue::new("fastmcp.link.kind", "http_ambient")])]
#[case::other(false, vec![])]
fn a_span_current_when_meta_names_the_parent_becomes_a_link(
    #[case] over_http: bool,
    #[case] attributes: Vec<KeyValue>,
) {
    let recording = Recording::start(Telemetry::default());
    let ctx = context_with_traceparent(over_http);

    let ambient = tracing::info_span!("ambient").entered();
    let span = tracing::info_span!(target: "fastmcp::telemetry", "request");
    fastmcp::telemetry::Telemetry::request_span(&Telemetry::default(), &span, &ctx);
    drop(span);
    drop(ambient);

    let request = recording.named("request", &SpanKind::Internal);
    let ambient = recording.named("ambient", &SpanKind::Internal);
    let links: Vec<_> = request
        .links
        .iter()
        .map(|l| (l.span_context.span_id(), l.attributes.clone()))
        .collect();
    assert_eq!(
        (
            request.parent_span_id.to_string(),
            request.span_context.trace_state().header(),
            links
        ),
        (
            "b7ad6b7169203331".to_owned(),
            "k=v".to_owned(),
            vec![(ambient.span_context.span_id(), attributes)]
        )
    );
}

#[rstest::rstest]
#[case::native(Mode::Native, "b7ad6b7169203331")]
#[case::off(Mode::Off, "0000000000000000")]
fn the_meta_names_the_parent_unless_telemetry_is_off(#[case] mode: Mode, #[case] parent: &str) {
    let recording = Recording::start(Telemetry::new(mode));
    let ctx = context_with_traceparent(false);

    let span = tracing::info_span!("request");
    fastmcp::telemetry::Telemetry::request_span(&Telemetry::new(mode), &span, &ctx);
    drop(span);

    assert_eq!(
        recording
            .named("request", &SpanKind::Internal)
            .parent_span_id
            .to_string(),
        parent
    );
}

#[test]
fn a_meta_without_a_valid_traceparent_names_no_parent() {
    let recording = Recording::start(Telemetry::default());
    let snapshot = json!({"requestId": 1, "method": "tools/call", "meta": {"traceparent": "nonsense", "tracestate": 3}, "httpHeaders": null, "accessToken": null});
    let snapshot = serde_json::from_value(snapshot).unwrap();
    let ctx = Context::detached(
        &FastMCP::new("s").handle(),
        snapshot,
        (),
        fastmcp::CancellationToken::new(),
    )
    .unwrap();

    let span = tracing::info_span!("request");
    fastmcp::telemetry::Telemetry::request_span(&Telemetry::default(), &span, &ctx);
    drop(span);

    assert_eq!(
        recording
            .named("request", &SpanKind::Internal)
            .parent_span_id
            .to_string(),
        "0000000000000000"
    );
}

#[test]
fn telemetry_from_the_environment_defaults_to_native() {
    // The variable is not set in the test environment.
    assert_eq!(Telemetry::from_env().map(|t| t.mode()), Ok(Mode::Native));
}

#[tokio::test]
async fn under_propagation_only_a_failed_call_records_no_span() {
    let telemetry = Telemetry::new(Mode::PropagationOnly);
    let recording = Recording::start(telemetry);
    let client = connect(&server(), telemetry).await;

    let _ = client
        .call_tool("failing_tool", json!({}))
        .await
        .unwrap_err();
    client.close().await.unwrap();

    assert_eq!(recording.spans().len(), 0);
}
