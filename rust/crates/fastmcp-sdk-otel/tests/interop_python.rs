//! fastmcp-sdk records the spans Python's `fastmcp` records, for the same
//! requests.  The Python peer is `interop/otel_python.py`, run with
//! `uv run --script`, which installs the `fastmcp` version pinned in the
//! script and writes each span it records to a file.  Every test here is
//! ignored because it needs uv and network access; `just interop` runs
//! them.
//!
//! Python's client sends the same requests to a Python server and to the
//! Rust server, both over HTTP, and the tests compare the server spans of
//! the two.  The Rust client sends the same requests to the Rust server,
//! and the tests compare its spans with Python's client spans.
//!
//! Both servers mask error details, so one tool's failure is masked and
//! another's, a tool error, is not.  The comparison covers each span's name,
//! kind, scope, status and its description, events with their attributes,
//! links, and attributes, for the `SERVER` and `INTERNAL` spans and the
//! `CLIENT` spans.  It leaves out what the two record differently by design,
//! which docs/telemetry.md lists: `mcp.session.id`, the JSON type of
//! `jsonrpc.request.id`, the exception event's `exception.type`,
//! `exception.stacktrace`, and `exception.escaped`, and the text and code
//! each server sends for a failure, which [`ROOT_MESSAGES`] and
//! [`ANSWERED_CODES`] map.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{future::Future, io, path::Path, process::Stdio, time::Duration};

use fastmcp::{
    Context, FastMCP,
    client::Client,
    prompts::{Arguments, Prompt},
    protocol::JsonObject,
    resources::{Params, Resource},
    tools::{Tool, ToolError},
    transport::HttpConfig,
};
use fastmcp_otel::{SCOPE, Telemetry};
use opentelemetry::trace::{SpanKind, Status, TracerProvider as _};
use opentelemetry_sdk::trace::{InMemorySpanExporter, SdkTracerProvider, SpanData};
use serde_json::{Map, Value, json};
use tempfile::TempDir;
use tokio::{net::TcpListener, process::Command, sync::oneshot};
use tracing_subscriber::layer::SubscriberExt as _;

const SCRIPT: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../../interop/otel_python.py");

/// A span as `describe` in the Python peer writes it, with what the two
/// record differently by design left out.
type Described = Map<String, Value>;

/// The attributes the comparison leaves out: the Rust server has no
/// session ID on a span.
const UNCOMPARED: [&str; 1] = ["mcp.session.id"];

/// The JSON-RPC codes the Rust server answers with where Python's answers
/// with another: a resource that does not exist is -32002, resource not
/// found, in Rust and -32602, invalid params, in Python.  A span records
/// the code its server sends.
const ANSWERED_CODES: [(&str, &str); 1] = [("-32002", "-32602")];

/// The exception event's attributes the comparison leaves out: Python names
/// the exception's class and adds its stack trace and whether it escaped;
/// a Rust error has no class and no stack trace.
const EVENT_DEPARTURES: [&str; 3] = [
    "exception.type",
    "exception.stacktrace",
    "exception.escaped",
];

/// The text the Rust server sends for each failure of the test requests
/// where Python `FastMCP` 4.2.8 sends other text, and Python's.  Both
/// record the text their client receives, so the spans differ only as the
/// messages do: Python quotes the URI of a missing resource.
const ROOT_MESSAGES: [(&str, &str); 1] = [(
    "unknown resource: missing://x",
    "Resource not found: 'missing://x'",
)];

/// `text` as Python's server would send it.
fn as_python(text: &Value) -> Value {
    let known = ROOT_MESSAGES.iter().find(|(rust, _)| text == rust);
    known.map_or(text.clone(), |(_, python)| json!(python))
}

/// `span` with the fields the comparison reads, its messages mapped with
/// `messages`.
fn compared(span: &Value, messages: fn(&Value) -> Value) -> Described {
    let mut attributes = span["attributes"].as_object().unwrap().clone();
    for key in UNCOMPARED {
        attributes.remove(key);
    }
    // Python records the request ID as a string, and Rust as its JSON type.
    if let Some(id) = attributes.get_mut("jsonrpc.request.id") {
        *id = Value::String(id.to_string().trim_matches('"').to_owned());
    }
    for key in ["error.type", "rpc.response.status_code"] {
        let Some(code) = attributes.get_mut(key) else {
            continue;
        };
        let known = ANSWERED_CODES.iter().find(|(rust, _)| code == rust);
        *code = known.map_or(code.clone(), |(_, python)| json!(python));
    }
    let events: Vec<Value> = span["events"]
        .as_array()
        .unwrap()
        .iter()
        .map(|e| event(e, messages))
        .collect();
    let fields = [
        ("name", span["name"].clone()),
        ("kind", span["kind"].clone()),
        ("scope", span["scope"].clone()),
        ("status", span["status"].clone()),
        ("description", messages(&span["description"])),
        ("events", Value::Array(events)),
        ("links", span["links"].clone()),
        ("attributes", Value::Object(attributes)),
    ];
    fields
        .into_iter()
        .map(|(key, value)| (key.to_owned(), value))
        .collect()
}

/// `event` with the attributes the comparison reads.
fn event(event: &Value, messages: fn(&Value) -> Value) -> Value {
    let mut attributes = event["attributes"].as_object().unwrap().clone();
    for key in EVENT_DEPARTURES {
        attributes.remove(key);
    }
    if let Some(message) = attributes.get_mut("exception.message") {
        *message = messages(message);
    }
    json!({"name": event["name"], "attributes": attributes})
}

/// `span` as the Python peer's `describe` writes it.
fn describe(span: &SpanData) -> Value {
    let kind = match span.span_kind {
        SpanKind::Server => "server",
        SpanKind::Client => "client",
        _ => "internal",
    };
    let (status, description) = match &span.status {
        Status::Unset => ("unset", String::new()),
        Status::Ok => ("ok", String::new()),
        Status::Error { description } => ("error", description.to_string()),
    };
    let attributes = |kvs: &[opentelemetry::KeyValue]| -> Map<String, Value> {
        kvs.iter()
            .map(|kv| (kv.key.to_string(), attribute(&kv.value)))
            .collect()
    };
    let events: Vec<Value> = span
        .events
        .iter()
        .map(|e| json!({"name": e.name, "attributes": attributes(&e.attributes)}))
        .collect();
    let links: Vec<Value> = span
        .links
        .iter()
        .map(|l| Value::Object(attributes(&l.attributes)))
        .collect();
    let attributes = attributes(&span.attributes);
    json!({
        "name": span.name,
        "kind": kind,
        "scope": span.instrumentation_scope.name(),
        "attributes": attributes,
        "status": status,
        "description": description,
        "events": events,
        "links": links,
        "trace_id": span.span_context.trace_id().to_string(),
        "span_id": span.span_context.span_id().to_string(),
        "parent_span_id": span.parent_span_id.to_string(),
    })
}

fn attribute(value: &opentelemetry::Value) -> Value {
    match value {
        opentelemetry::Value::Bool(b) => json!(b),
        opentelemetry::Value::I64(i) => json!(i),
        opentelemetry::Value::F64(f) => json!(f),
        other => json!(other.as_str()),
    }
}

/// The server Python's `server()` in the peer builds.
fn server() -> FastMCP {
    FastMCP::new("test-server")
        .mask_error_details(true)
        .tool(Tool::new(
            "greet",
            |_: Context, args: JsonObject| async move {
                let name = args.get("name").and_then(Value::as_str).unwrap_or("");
                format!("Hello, {name}!")
            },
        ))
        .tool(Tool::new(
            "failing_tool",
            |_: Context, _: JsonObject| async {
                Err::<String, ToolError>(io::Error::other("password=hunter2").into())
            },
        ))
        .tool(Tool::new(
            "refusing_tool",
            |_: Context, _: JsonObject| async {
                Err::<String, ToolError>(ToolError::new("Something went wrong"))
            },
        ))
        .resource(
            Resource::new("config://app", |_: Context, _: Params| async {
                "app_config_data"
            })
            .unwrap(),
        )
        .resource(
            Resource::new("users://{user_id}/profile", |_: Context, _: Params| async {
                "profile"
            })
            .unwrap(),
        )
        .prompt(Prompt::new("greeting", |_: Context, _: Arguments| async {
            "Hello!"
        }))
        .mount(&child_server(), Some("child"))
        .mount(&vault(), Some("vault"))
}

/// The server the Python peer mounts in the namespace `child`.
fn child_server() -> FastMCP {
    FastMCP::new("child-server")
        .tool(Tool::new("child_tool", |_: Context, _: JsonObject| async {
            "child result"
        }))
        .resource(
            Resource::new("items://{item_id}", |_: Context, _: Params| async {
                "item"
            })
            .unwrap(),
        )
}

/// The server the Python peer mounts in the namespace `vault`: it masks
/// error details, and its tool fails with a secret.
fn vault() -> FastMCP {
    FastMCP::new("vault")
        .mask_error_details(true)
        .tool(Tool::new("unlock", |_: Context, _: JsonObject| async {
            Err::<String, ToolError>(io::Error::other("password=hunter2").into())
        }))
}

/// The requests `send_requests` in the Python peer sends.
async fn send_requests(client: &Client) {
    client
        .call_tool("greet", json!({"name": "World"}))
        .await
        .unwrap();
    client.read_resource("config://app").await.unwrap();
    client.read_resource("users://123/profile").await.unwrap();
    client
        .get_prompt("greeting", json!({"name": "World"}))
        .await
        .unwrap();
    client.list_tools().await.unwrap();
    client
        .call_tool("child_child_tool", json!({}))
        .await
        .unwrap();
    client.read_resource("items://child/7").await.unwrap();
    let _ = client
        .call_tool("vault_unlock", json!({}))
        .await
        .unwrap_err();
    let _ = client
        .call_tool("failing_tool", json!({}))
        .await
        .unwrap_err();
    let _ = client
        .call_tool("refusing_tool", json!({}))
        .await
        .unwrap_err();
    let _ = client.read_resource("missing://x").await.unwrap_err();
}

/// Records the spans fastmcp exports on this thread while it lives.
struct Recording {
    exporter: InMemorySpanExporter,
    _guard: tracing::subscriber::DefaultGuard,
}

impl Recording {
    fn start() -> Self {
        let exporter = InMemorySpanExporter::default();
        let provider = SdkTracerProvider::builder()
            .with_simple_exporter(exporter.clone())
            .build();
        let layer = Telemetry::default().layer(provider.tracer(SCOPE));
        let guard = tracing::subscriber::set_default(tracing_subscriber::registry().with(layer));
        Self {
            exporter,
            _guard: guard,
        }
    }

    fn spans(&self) -> Vec<Value> {
        let spans = self.exporter.get_finished_spans().unwrap();
        spans.iter().map(describe).collect()
    }
}

fn uv(args: &[&str]) -> Command {
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", SCRIPT])
        .args(args)
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    command
}

async fn bounded<T>(run: impl Future<Output = T>) -> T {
    tokio::time::timeout(Duration::from_secs(180), run)
        .await
        .unwrap()
}

/// Runs the Python peer with `args` and the path of a file for its spans,
/// and reads the spans it wrote.
async fn python(args: &[&str]) -> Vec<Value> {
    let dir = TempDir::new().unwrap();
    let path = dir.path().join("spans.jsonl");
    let status = bounded(uv(&[args, &[path.to_str().unwrap()]].concat()).status()).await;
    assert!(status.unwrap().success(), "the Python peer failed");
    read_spans(&path)
}

fn read_spans(path: &Path) -> Vec<Value> {
    let text = std::fs::read_to_string(path).unwrap();
    text.lines()
        .map(|line| serde_json::from_str(line).unwrap())
        .collect()
}

/// The spans of the `kinds` from fastmcp, compared with their messages
/// mapped with `messages`, in the order of their request IDs.
fn of_kinds(spans: &[Value], kinds: &[&str], messages: fn(&Value) -> Value) -> Vec<Described> {
    let mut spans: Vec<&Value> = spans
        .iter()
        .filter(|s| s["scope"] == SCOPE && kinds.iter().any(|kind| s["kind"] == *kind))
        .collect();
    spans.sort_by_key(|s| s["attributes"]["jsonrpc.request.id"].to_string());
    spans
        .into_iter()
        .map(|span| compared(span, messages))
        .collect()
}

/// The spans of the `kinds` the Rust port recorded, with its messages
/// mapped to Python's.
fn rust_spans(spans: &[Value], kinds: &[&str]) -> Vec<Described> {
    of_kinds(spans, kinds, as_python)
}

/// The `INTERNAL` span Python records when a read of a URI that no
/// resource serves lists a mounted server's templates to search them, which
/// docs/telemetry.md lists as a difference: fastmcp-sdk records no span for
/// that search.
const SEARCH_SPAN: &str = "resources/templates/list";

/// The spans of the `kinds` Python recorded, without its search spans.
fn python_spans(spans: &[Value], kinds: &[&str]) -> Vec<Described> {
    let search = |s: &&Value| s["kind"] == "internal" && s["name"] == SEARCH_SPAN;
    let spans: Vec<Value> = spans.iter().filter(|s| !search(s)).cloned().collect();
    of_kinds(&spans, kinds, Value::clone)
}

/// Serves the Rust server over HTTP on a free port while Python's client
/// sends it the requests, and returns the Rust server's spans and Python's
/// client spans.
async fn python_client_against_rust() -> (Vec<Value>, Vec<Value>) {
    let recording = Recording::start();
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let mcp = server().telemetry(Telemetry::default());
    let serving = tokio::spawn(async move {
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });

    let client_spans = python(&["call", &url]).await;
    drop(stop);
    bounded(serving).await.unwrap().unwrap();
    (recording.spans(), client_spans)
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_rust_server_records_the_spans_pythons_server_records() {
    let python_spans = python(&["serve-and-call"]).await;
    let (rust_spans, _) = python_client_against_rust().await;

    let kinds = ["server", "internal"];
    let (rust_servers, python_servers) = (
        self::rust_spans(&rust_spans, &kinds),
        self::python_spans(&python_spans, &kinds),
    );
    let differing: Vec<_> = rust_servers
        .iter()
        .zip(&python_servers)
        .filter(|(r, p)| r != p)
        .collect();
    assert_eq!(
        (rust_servers.len(), differing),
        (python_servers.len(), vec![])
    );
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_rust_servers_spans_are_children_of_pythons_client_spans() {
    let (rust_spans, client_spans) = python_client_against_rust().await;

    let parent_of = |span: &Value| {
        let parent = client_spans
            .iter()
            .find(|c| c["span_id"] == span["parent_span_id"]);
        parent.map(|c| (c["name"].clone(), c["trace_id"].clone()))
    };
    let server_spans: Vec<&Value> = rust_spans
        .iter()
        .filter(|s| s["kind"] == "server" && s["name"] != "server/discover")
        .collect();
    let parents: Vec<_> = server_spans.iter().map(|s| parent_of(s)).collect();
    // Python's client sends each request inside the span the MCP SDK
    // records for it, "MCP send" and the name, under its own client span.
    let send = |s: &Value| Value::String(format!("MCP send {}", s["name"].as_str().unwrap()));
    let want: Vec<_> = server_spans
        .iter()
        .map(|s| Some((send(s), s["trace_id"].clone())))
        .collect();
    assert_eq!(parents, want);
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_rust_client_records_the_spans_pythons_client_records() {
    let python_spans = python(&["serve-and-call"]).await;
    let recording = Recording::start();
    let telemetry = Telemetry::default();
    let mcp = server().telemetry(telemetry);
    let client = Client::builder()
        .telemetry(telemetry)
        .connect(&mcp)
        .await
        .unwrap();

    send_requests(&client).await;
    client.close().await.unwrap();

    let rust_clients = rust_spans(&recording.spans(), &["client"]);
    let python_clients = self::python_spans(&python_spans, &["client"]);
    assert_eq!(names(&rust_clients), names(&python_clients));
    assert_eq!(rust_clients, python_clients);
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_rust_servers_error_text_is_what_pythons_client_records() {
    let (rust_spans, client_spans) = python_client_against_rust().await;

    let span = |id: &Value| client_spans.iter().find(|c| c["span_id"] == *id).unwrap();
    let failed: Vec<&Value> = rust_spans
        .iter()
        .filter(|s| s["status"] == "error" && s["kind"] == "server")
        .collect();
    let caller =
        |s: &Value| span(&span(&s["parent_span_id"])["parent_span_id"])["description"].clone();
    let texts: Vec<_> = failed
        .iter()
        .map(|s| (s["description"].clone(), caller(s)))
        .collect();
    let want: Vec<_> = failed
        .iter()
        .map(|s| (s["description"].clone(), s["description"].clone()))
        .collect();
    assert_eq!((failed.len(), texts), (4, want));
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn no_rust_span_holds_the_secret_the_server_masks() {
    let (rust_spans, _) = python_client_against_rust().await;

    let exported = serde_json::to_string(&rust_spans).unwrap();
    assert!(!exported.contains("hunter2"), "{exported}");
}

fn names(spans: &[Described]) -> Vec<String> {
    spans
        .iter()
        .map(|s| s["name"].as_str().unwrap().to_owned())
        .collect()
}
