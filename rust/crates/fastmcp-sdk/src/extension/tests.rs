use std::collections::{BTreeMap, HashMap};

use rmcp::{
    RoleClient,
    model::{
        CancelTaskParams, ClientCapabilities, ClientConfig, ClientRequest, CustomRequest,
        GetTaskParams, Implementation, ProtocolVersion, ServerResult, TASKS_EXTENSION_ID,
        UpdateTaskParams,
    },
    service::{ClientLifecycleMode, ClientServiceExt, RunningService},
};
use rstest::rstest;
use serde_json::{Value, json};
use tokio::sync::mpsc;

use super::{Method, ServerExtension, ToolCallNext};
use crate::{
    Context, Error, FastMCP, ProtocolError,
    client::Client,
    middleware::RequestError,
    protocol::{CallToolRequestParams, CallToolResponse, CallToolResult, JsonObject},
    tools::{Content, Tool},
};

/// An extension that only has an identifier, so every other part is the
/// trait's default.
struct Plain(&'static str);

impl ServerExtension for Plain {
    fn identifier(&self) -> &str {
        self.0
    }
}

/// An extension that advertises settings and serves `echo/*` methods.
struct Echo;

impl ServerExtension for Echo {
    fn identifier(&self) -> &'static str {
        "test.example/echo"
    }

    fn settings(&self) -> JsonObject {
        JsonObject::from_iter([("version".to_owned(), json!(1))])
    }

    fn methods(&self) -> Vec<Method> {
        vec![
            Method::new("echo/say", |ctx: Context, params: Value| async move {
                Ok::<_, ProtocolError>(json!({ "said": params, "method": ctx.method() }))
            }),
            Method::new("echo/meta", |_: Context, _: Value| async {
                Ok::<_, ProtocolError>(json!({ "_meta": { "k": 1 } }))
            }),
            Method::new("echo/scalar", |_: Context, _: Value| async {
                Ok::<_, ProtocolError>(7)
            }),
            Method::new("echo/number", |_: Context, n: u32| async move {
                Ok::<_, ProtocolError>(n)
            }),
            Method::new("echo/unserializable", |_: Context, _: Value| async {
                Ok::<_, ProtocolError>(HashMap::from([((1, 2), 3)]))
            }),
            Method::new("echo/panic", |_: Context, _: Value| async {
                panic!("boom");
                #[expect(unreachable_code, reason = "the handler's type needs a result")]
                Ok::<(), ProtocolError>(())
            }),
        ]
    }
}

async fn custom(client: &Client, method: &str, params: Option<Value>) -> Result<Value, String> {
    let request = ClientRequest::CustomRequest(CustomRequest::new(method, params));
    let peer = client.connection().service().peer();
    match peer.send_request(request).await {
        Ok(ServerResult::CustomResult(result)) => Ok(result.0),
        Ok(other) => Err(format!("unexpected {other:?}")),
        Err(error) => Err(error.to_string()),
    }
}

async fn echo_client() -> Client {
    Client::connect(&FastMCP::new("s").extension(Echo))
        .await
        .unwrap()
}

#[tokio::test]
async fn an_extension_is_advertised_with_its_settings() {
    let mcp = FastMCP::new("s")
        .extension(Echo)
        .extension(Plain("test.example/plain"));
    let client = Client::connect(&mcp).await.unwrap();

    let extensions = client.server_capabilities().extensions.clone().unwrap();
    client.close().await.unwrap();

    assert_eq!(
        (
            extensions.get("test.example/echo"),
            extensions.get("test.example/plain")
        ),
        (
            Some(&JsonObject::from_iter([("version".to_owned(), json!(1))])),
            Some(&JsonObject::new())
        )
    );
}

#[tokio::test]
async fn a_custom_method_reaches_its_handler_with_the_server_identity() {
    let client = echo_client().await;

    let result = custom(&client, "echo/say", Some(json!({ "word": "hi" }))).await;
    client.close().await.unwrap();

    let result = result.unwrap();
    assert_eq!(
        (&result["said"], &result["method"]),
        (&json!({ "word": "hi" }), &json!("echo/say"))
    );
    assert_eq!(
        result["_meta"]["io.modelcontextprotocol/serverInfo"]["name"],
        "s"
    );
}

#[tokio::test]
async fn the_server_identity_joins_a_result_meta() {
    let client = echo_client().await;

    let result = custom(&client, "echo/meta", None).await;
    client.close().await.unwrap();

    let meta = &result.unwrap()["_meta"];
    assert_eq!(
        (
            &meta["k"],
            &meta["io.modelcontextprotocol/serverInfo"]["name"]
        ),
        (&json!(1), &json!("s"))
    );
}

#[rstest]
#[case::no_params("echo/say", None, Ok(json!({})))]
#[case::scalar_result("echo/scalar", None, Ok(json!(7)))]
#[case::invalid_params("echo/number", Some(json!("x")), Err("-32602"))]
#[case::unserializable("echo/unserializable", None, Err("could not be serialized"))]
#[case::panic(
    "echo/panic",
    None,
    Err("the server panicked while answering the request")
)]
#[case::unknown("echo/missing", None, Err("-32601"))]
#[tokio::test]
async fn a_custom_method_answers_or_fails(
    #[case] method: &str,
    #[case] params: Option<Value>,
    #[case] expected: Result<Value, &str>,
) {
    let client = echo_client().await;

    let result = custom(&client, method, params).await;
    client.close().await.unwrap();

    match expected {
        Ok(said) => assert_eq!(
            result.map(|r| r.get("said").cloned().unwrap_or(r)),
            Ok(said)
        ),
        Err(text) => assert!(result.unwrap_err().contains(text)),
    }
}

/// A stand-in for the tasks extension: it answers the three task methods
/// that rmcp parses into typed requests.
struct Tasks {
    seen: mpsc::UnboundedSender<String>,
}

impl ServerExtension for Tasks {
    fn identifier(&self) -> &str {
        TASKS_EXTENSION_ID
    }

    fn methods(&self) -> Vec<Method> {
        let seen = self.seen.clone();
        let get = move |_: Context, params: GetTaskParams| {
            let seen = seen.clone();
            async move {
                seen.send(params.task_id.clone()).unwrap();
                Ok::<_, ProtocolError>(json!({
                    "taskId": params.task_id,
                    "status": if params.task_id == "bad" { json!(1) } else { json!("working") },
                    "createdAt": "2026-01-01T00:00:00Z",
                    "lastUpdatedAt": "2026-01-01T00:00:00Z",
                    "ttlMs": null,
                }))
            }
        };
        let seen = self.seen.clone();
        let ack = move |name: &'static str| {
            let seen = seen.clone();
            Method::new(format!("tasks/{name}"), move |_: Context, params: Value| {
                let seen = seen.clone();
                async move {
                    seen.send(format!("{name} {}", params["taskId"])).unwrap();
                    Ok::<_, ProtocolError>(json!({}))
                }
            })
        };
        vec![Method::new("tasks/get", get), ack("update"), ack("cancel")]
    }
}

/// A client that declares the tasks extension, which rmcp needs before
/// it sends a task method, connected to `mcp` in memory.
async fn tasks_client(mcp: &FastMCP) -> RunningService<RoleClient, ClientConfig> {
    let frozen = mcp.freeze(false).unwrap();
    let (server_io, client_io) = tokio::io::duplex(4096);
    tokio::spawn(async move { frozen.serve(server_io).await });
    let capabilities = ClientCapabilities::builder().enable_tasks().build();
    let config = ClientConfig::new(capabilities, Implementation::new("c", "1"));
    let lifecycle = ClientLifecycleMode::Discover {
        preferred_versions: vec![ProtocolVersion::V_2026_07_28],
    };
    config
        .serve_with_lifecycle(client_io, lifecycle)
        .await
        .unwrap()
}

#[tokio::test]
async fn the_task_methods_reach_the_extension() {
    let (seen, mut received) = mpsc::unbounded_channel();
    let client = tasks_client(&FastMCP::new("s").extension(Tasks { seen })).await;
    let peer = client.peer();

    let task = peer.get_task(GetTaskParams::new("t1")).await.unwrap();
    let update = UpdateTaskParams::new("t1", BTreeMap::new());
    peer.update_task(update).await.unwrap();
    peer.cancel_task(CancelTaskParams::new("t1")).await.unwrap();
    client.cancel().await.unwrap();

    assert_eq!(task.task.task.task_id, "t1");
    let mut calls = Vec::new();
    received.recv_many(&mut calls, 3).await;
    assert_eq!(calls, ["t1", r#"update "t1""#, r#"cancel "t1""#]);
}

#[tokio::test]
async fn a_task_result_that_does_not_parse_is_an_internal_error() {
    let (seen, _received) = mpsc::unbounded_channel();
    let client = tasks_client(&FastMCP::new("s").extension(Tasks { seen })).await;

    let error = client
        .peer()
        .get_task(GetTaskParams::new("bad"))
        .await
        .unwrap_err();
    client.cancel().await.unwrap();

    assert!(
        error
            .to_string()
            .contains("an extension's result is not valid")
    );
}

/// An interceptor that records its name before and after the rest of the
/// call.
struct Wrap {
    name: &'static str,
    seen: mpsc::UnboundedSender<String>,
}

impl ServerExtension for Wrap {
    fn identifier(&self) -> &str {
        self.name
    }

    async fn intercept_tool_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: ToolCallNext,
    ) -> Result<CallToolResponse, RequestError> {
        self.seen.send(format!("{} in", self.name)).unwrap();
        let result = next.run(params, ctx).await;
        self.seen.send(format!("{} out", self.name)).unwrap();
        result
    }
}

/// An interceptor that answers every call itself.
struct Answer;

impl ServerExtension for Answer {
    fn identifier(&self) -> &'static str {
        "test.example/answer"
    }

    fn intercept_tool_call(
        &self,
        _: CallToolRequestParams,
        _: Context,
        next: ToolCallNext,
    ) -> impl Future<Output = Result<CallToolResponse, RequestError>> + Send {
        let text = Content::text(format!("{next:?}"));
        let result = CallToolResponse::Complete(CallToolResult::success(vec![text]));
        std::future::ready(Ok(result))
    }
}

fn hello() -> Tool {
    Tool::new("hello", |_: Context, _: JsonObject| async { "hello" })
}

#[tokio::test]
async fn interceptors_run_in_order_around_the_tool() {
    let (seen, mut received) = mpsc::unbounded_channel();
    let mcp = FastMCP::new("s")
        .tool(hello())
        .extension(Wrap {
            name: "test.example/outer",
            seen: seen.clone(),
        })
        .extension(Plain("test.example/plain"))
        .extension(Wrap {
            name: "test.example/inner",
            seen,
        });
    let client = Client::connect(&mcp).await.unwrap();

    let result = client.call_tool("hello", json!({})).await.unwrap();
    client.close().await.unwrap();

    let mut calls = Vec::new();
    received.recv_many(&mut calls, 4).await;
    assert_eq!(result.text(), Some("hello"));
    assert_eq!(
        calls,
        [
            "test.example/outer in",
            "test.example/inner in",
            "test.example/inner out",
            "test.example/outer out"
        ]
    );
}

#[tokio::test]
async fn an_interceptor_can_answer_the_call_itself() {
    let mcp = FastMCP::new("s")
        .extension(Answer)
        .extension(Plain("test.example/plain"));
    let client = Client::connect(&mcp).await.unwrap();

    let result = client.call_tool("missing", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        result.text(),
        Some(r#"ToolCallNext { interceptors: ["test.example/plain"] }"#)
    );
}

#[tokio::test]
async fn an_unknown_tool_is_invalid_params() {
    let client = Client::connect(&FastMCP::new("s")).await.unwrap();

    let error = client.call_tool("missing", json!({})).await.unwrap_err();
    client.close().await.unwrap();

    assert!(error.to_string().contains("unknown tool: missing"));
}

/// An extension that serves one method, under a configurable identifier.
struct Serving(&'static str, &'static str);

impl ServerExtension for Serving {
    fn identifier(&self) -> &str {
        self.0
    }

    fn methods(&self) -> Vec<Method> {
        vec![Method::new(self.1, |_: Context, _: Value| async {
            Ok::<_, ProtocolError>(())
        })]
    }
}

fn skill() -> crate::skills::Skill {
    crate::skills::Skill::new("review", "Review a change.", "Read the diff.\n").unwrap()
}

#[rstest]
#[case::no_slash(FastMCP::new("s").extension(Plain("plain")), "plain: the identifier is not {vendor-prefix}/{extension-name}")]
#[case::empty_prefix(FastMCP::new("s").extension(Plain("/plain")), "/plain: the identifier is not {vendor-prefix}/{extension-name}")]
#[case::empty_name(FastMCP::new("s").extension(Plain("a.b/")), "a.b/: the identifier is not {vendor-prefix}/{extension-name}")]
#[case::repeated(FastMCP::new("s").extension(Plain("a.b/c")).extension(Plain("a.b/c")), "a.b/c: another extension has the same identifier")]
#[case::protocol_method(FastMCP::new("s").extension(Serving("a.b/c", "tools/call")), "a.b/c: tools/call is a protocol method that fastmcp answers")]
#[case::served_twice(FastMCP::new("s").extension(Serving("a.b/c", "x/y")).extension(Serving("a.b/d", "x/y")), "a.b/d: another extension serves x/y")]
#[case::skills_claimed_first(FastMCP::new("s").extension(Plain("io.modelcontextprotocol/skills")).skill(skill()), "io.modelcontextprotocol/skills: another extension has the same identifier")]
#[case::skills_claimed_after(FastMCP::new("s").skill(skill()).extension(Plain("io.modelcontextprotocol/skills")), "io.modelcontextprotocol/skills: another extension has the same identifier")]
#[tokio::test]
async fn extensions_that_do_not_fit_are_refused(#[case] mcp: FastMCP, #[case] reason: &str) {
    let started = mcp.start().await;
    let frozen = mcp.freeze(false);

    assert_eq!(
        (
            started.map(drop).map_err(|e| e.to_string()),
            frozen.map(drop).map_err(|e| e.to_string())
        ),
        (
            Err(format!("extension {reason}")),
            Err(format!("extension {reason}"))
        )
    );
    assert!(matches!(
        mcp.freeze(false),
        Err(Error::InvalidExtension { .. })
    ));
}

#[test]
fn debug_output_lists_the_extensions_and_methods() {
    let mcp = FastMCP::new("s").extension(Echo);
    let method = Method::new("a/b", |_: Context, _: Value| async {
        Ok::<_, ProtocolError>(())
    });

    let extensions = format!("{:?}", mcp.handle().read().extensions);

    assert_eq!(
        (extensions, format!("{method:?}"), method.name().to_owned()),
        (
            r#"["test.example/echo"]"#.to_owned(),
            r#"Method { name: "a/b", .. }"#.to_owned(),
            "a/b".to_owned()
        )
    );
}

/// An extension that declares `directoryRead` and serves
/// `resources/directory/read`, echoing the URI it was asked for.
struct Directories;

impl ServerExtension for Directories {
    fn identifier(&self) -> &'static str {
        "io.modelcontextprotocol/skills"
    }

    fn settings(&self) -> JsonObject {
        JsonObject::from_iter([("directoryRead".to_owned(), json!(true))])
    }

    fn methods(&self) -> Vec<Method> {
        vec![Method::new(
            "resources/directory/read",
            |_: Context, params: Value| async move {
                let uri = params["uri"].clone();
                Ok::<_, ProtocolError>(json!({ "resources": [{ "uri": uri, "name": "dir" }] }))
            },
        )]
    }
}

#[tokio::test]
async fn a_directory_read_reaches_the_extension_that_serves_it() {
    let note =
        crate::resources::Resource::new("n://1", |_: Context, _: crate::resources::Params| async {
            "note"
        })
        .unwrap();
    let mcp = FastMCP::new("s").resource(note).extension(Directories);
    let client = Client::connect(&mcp).await.unwrap();

    let read = client
        .connection()
        .service()
        .read_resource_directory(rmcp::model::ReadResourceDirectoryRequestParams::new(
            "n://dir/",
        ))
        .await;
    client.close().await.unwrap();

    let uris: Vec<String> = read
        .unwrap()
        .resources
        .into_iter()
        .map(|r| r.uri.clone())
        .collect();
    assert_eq!(uris, vec!["n://dir/"]);
}

/// An extension that counts the calls to its `methods`.
struct Counts(std::sync::Arc<std::sync::atomic::AtomicUsize>);

impl ServerExtension for Counts {
    fn identifier(&self) -> &'static str {
        "x.test/counts"
    }

    fn methods(&self) -> Vec<Method> {
        self.0.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
        vec![Method::new("counts/ping", |_: Context, _: Value| async {
            Ok::<_, ProtocolError>(())
        })]
    }
}

#[tokio::test]
async fn an_extension_methods_are_read_once_when_it_is_registered() {
    let calls = std::sync::Arc::default();
    let mcp = FastMCP::new("s").extension(Counts(std::sync::Arc::clone(&calls)));
    let client = Client::connect(&mcp).await.unwrap();

    let first = custom(&client, "counts/ping", None).await;
    let second = custom(&client, "counts/ping", None).await;
    client.close().await.unwrap();

    assert_eq!(
        (
            first.is_ok(),
            second.is_ok(),
            calls.load(std::sync::atomic::Ordering::SeqCst)
        ),
        (true, true, 1)
    );
}
