//! Tools built with `Tool::new`, called through the in-memory client.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{fmt, sync::Arc};

use fastmcp::{
    Context, FastMCP, Json, ProtocolError, State,
    client::{Client, ClientError},
    protocol::{self, ContentBlock},
    tools::{self, Audio, File, Image, IntoToolResult, Tool, ToolDef, ToolError, ToolResult},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[derive(Deserialize, JsonSchema)]
struct Pair {
    /// The first addend.
    a: i64,
    b: i64,
}

fn add() -> Tool {
    Tool::new(
        "add",
        |_: Context, args: Pair| async move { args.a + args.b },
    )
}

/// A tool named `name` that ignores its arguments and returns `value`.
fn returning<R: IntoToolResult + Clone + Send + Sync + 'static>(name: &str, value: R) -> Tool {
    Tool::new(name, move |_: Context, _: Empty| {
        let value = value.clone();
        async move { value }
    })
}

async fn connect(mcp: &FastMCP) -> Client {
    Client::connect(mcp).await.unwrap()
}

async fn call(tool: Tool) -> protocol::CallToolResult {
    let client = connect(&FastMCP::new("tools").tool(tool)).await;
    let result = client.call_tool_raw("t", json!({})).await.unwrap();
    client.close().await.unwrap();
    result
}

async fn listed(tool: Tool) -> Value {
    let client = connect(&FastMCP::new("tools").tool(tool)).await;
    let tools = client.list_tools().await.unwrap();
    client.close().await.unwrap();
    serde_json::to_value(&tools[0]).unwrap()
}

#[tokio::test]
async fn a_tool_adds_through_the_client() {
    let client = connect(&FastMCP::new("calc").tool(add())).await;

    let result = client
        .call_tool("add", json!({ "a": 2, "b": 3 }))
        .await
        .unwrap();

    assert_eq!(result.data::<i64>().unwrap(), 5);
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_integer_result_is_wrapped_in_an_object() {
    let result = call(returning("t", 5_i64)).await;

    assert_eq!(
        (
            result.structured_content,
            result.content,
            json!(result.meta.unwrap()["fastmcp"])
        ),
        (
            Some(json!({ "result": 5 })),
            vec![ContentBlock::text("5")],
            json!({ "wrap_result": true })
        )
    );
}

#[derive(Clone, Serialize, JsonSchema)]
struct Forecast {
    city: String,
    high_c: f64,
}

fn forecast() -> Json<Forecast> {
    Json(Forecast {
        city: "Oslo".to_owned(),
        high_c: 21.5,
    })
}

fn full_result() -> ToolResult {
    let meta = json!({ "k": "v" }).as_object().cloned().unwrap();
    ToolResult::new([ContentBlock::text("hi")])
        .structured(json!([1]))
        .meta(meta)
}

fn text(text: &str) -> Value {
    json!([{ "type": "text", "text": text }])
}

#[rstest]
#[case::string(returning("t", "text".to_owned()), text("text"), Some(json!({ "result": "text" })))]
#[case::str(returning("t", "static"), text("static"), Some(json!({ "result": "static" })))]
#[case::unit(returning("t", ()), json!([]), None)]
#[case::content(returning("t", ContentBlock::text("block")), text("block"), None)]
#[case::image(
    returning("t", Image::new(b"png".to_vec(), "image/png")),
    json!([{ "type": "image", "data": "cG5n", "mimeType": "image/png" }]),
    None
)]
#[case::audio(
    returning("t", Audio::new(b"wav".to_vec(), "audio/wav")),
    json!([{ "type": "audio", "data": "d2F2", "mimeType": "audio/wav" }]),
    None
)]
#[case::file(
    returning("t", File::new("a.txt", b"hi".to_vec(), "text/plain")),
    json!([{ "type": "resource", "resource": { "uri": "file:///a.txt", "blob": "aGk=", "mimeType": "text/plain" } }]),
    None
)]
#[case::json(
    returning("t", forecast()),
    text(r#"{"city":"Oslo","high_c":21.5}"#),
    Some(json!({ "city": "Oslo", "high_c": 21.5 }))
)]
#[case::float(returning("t", 1.5_f64), text("1.5"), Some(json!({ "result": 1.5 })))]
#[case::bool(returning("t", true), text("true"), Some(json!({ "result": true })))]
#[case::list(returning("t", Json(vec![1, 2])), text("[1,2]"), Some(json!({ "result": [1, 2] })))]
#[case::any(returning("t", Json(json!(3))), text("3"), None)]
#[case::tool_result(returning("t", full_result()), text("hi"), Some(json!([1])))]
#[case::ok(returning("t", Ok::<_, Broken>(7_u8)), text("7"), Some(json!({ "result": 7 })))]
#[tokio::test]
async fn each_return_type_becomes_a_result(
    #[case] tool: Tool,
    #[case] content: Value,
    #[case] structured: Option<Value>,
) {
    let result = call(tool).await;

    assert_eq!(
        (
            serde_json::to_value(result.content).unwrap(),
            result.structured_content,
            result.is_error
        ),
        (content, structured, Some(false))
    );
}

#[tokio::test]
async fn a_full_result_keeps_its_meta() {
    let result = call(returning("t", full_result())).await;

    assert_eq!(serde_json::to_value(result.meta).unwrap()["k"], "v");
}

#[rstest]
#[case::string(returning("t", "text".to_owned()), json!("text"))]
#[case::str(returning("t", "static"), json!("static"))]
#[case::integer(returning("t", 5_i64), json!(5))]
#[case::array(returning("t", Json(vec![1, 2])), json!([1, 2]))]
#[tokio::test]
async fn non_object_results_mark_the_wire_wrapper(#[case] tool: Tool, #[case] value: Value) {
    let client = connect(&FastMCP::new("tools").tool(tool)).await;
    let result = client.call_tool("t", json!({})).await.unwrap();

    assert_eq!(
        result.raw().structured_content,
        Some(json!({ "result": value }))
    );
    assert_eq!(
        serde_json::to_value(&result.raw().meta).unwrap()["fastmcp"]["wrap_result"],
        true
    );
    assert_eq!(result.data::<Value>().unwrap(), value);
    client.close().await.unwrap();
}

#[tokio::test]
async fn object_results_have_no_wire_wrapper() {
    let result = call(returning("t", forecast())).await;

    assert_eq!(
        result.structured_content,
        Some(json!({ "city": "Oslo", "high_c": 21.5 }))
    );
    assert_eq!(
        result.meta.as_ref().and_then(|meta| meta.get("fastmcp")),
        None
    );
}

#[rstest]
#[case::string(returning("t", "text".to_owned()), "text")]
#[case::static_str(returning("t", "text"), "text")]
#[case::integer(returning("t", 5_i64), "5")]
#[case::boolean(returning("t", true), "true")]
#[case::array(returning("t", Json(vec![1, 2])), "[1,2]")]
#[case::value(returning("t", Json(json!(3))), "3")]
#[tokio::test]
async fn non_objects_without_a_schema_are_text_only(#[case] tool: Tool, #[case] expected: &str) {
    let result = call(tool.output_schema(Value::Null)).await;

    assert_eq!(result.content, vec![ContentBlock::text(expected)]);
    assert_eq!(result.structured_content, None);
    assert_eq!(
        result.meta.as_ref().and_then(|meta| meta.get("fastmcp")),
        None
    );
}

#[rstest]
#[case::object(returning("t", forecast()), json!({"city": "Oslo", "high_c": 21.5}))]
#[case::value(returning("t", Json(json!({"x": 1}))), json!({"x": 1}))]
#[case::explicit(returning("t", full_result()), json!([1]))]
#[tokio::test]
async fn objects_and_explicit_results_stay_structured_without_a_schema(
    #[case] tool: Tool,
    #[case] expected: Value,
) {
    let result = call(tool.output_schema(Value::Null)).await;

    assert_eq!(result.structured_content, Some(expected));
}

/// The output schema of a tool that returns a value of `schema`.
fn wrapping(schema: &Value) -> Value {
    json!({
        "type": "object",
        "properties": { "result": schema },
        "required": ["result"],
        "x-fastmcp-wrap-result": true
    })
}

// A recursive type whose schema is not an object.
#[derive(Clone, Serialize, JsonSchema)]
#[expect(
    dead_code,
    reason = "only the schema of the recursive variant is under test"
)]
enum Expr {
    Number(i64),
    Negate(Box<Expr>),
}

#[rstest]
#[case::string(returning("t", String::new()), wrapping(&json!({ "type": "string" })))]
#[case::str(returning("t", "static"), wrapping(&json!({ "type": "string" })))]
#[case::integer(returning("t", 1_i64), wrapping(&json!({ "type": "integer", "format": "int64" })))]
#[case::result(returning("t", Ok::<_, Broken>(true)), wrapping(&json!({ "type": "boolean" })))]
#[case::any(returning("t", Json(json!(1))), Value::Null)]
#[case::recursive(
    returning("t", Json(Expr::Number(1))),
    json!({
        "type": "object",
        "properties": {
            "result": {
                "oneOf": [
                    {
                        "type": "object",
                        "properties": { "Number": { "type": "integer", "format": "int64" } },
                        "required": ["Number"],
                        "additionalProperties": false
                    },
                    {
                        "type": "object",
                        "properties": { "Negate": { "$ref": "#/properties/result" } },
                        "required": ["Negate"],
                        "additionalProperties": false
                    }
                ]
            }
        },
        "required": ["result"],
        "x-fastmcp-wrap-result": true
    })
)]
#[case::json(
    returning("t", forecast()),
    json!({
        "type": "object",
        "properties": {
            "city": { "type": "string" },
            "high_c": { "type": "number", "format": "double" }
        },
        "required": ["city", "high_c"]
    })
)]
#[tokio::test]
async fn output_schemas_come_from_the_return_type(#[case] tool: Tool, #[case] schema: Value) {
    assert_eq!(listed(tool).await["outputSchema"], schema);
}

// A recursive type that a list holds, so its schema is in `$defs`.
#[derive(Clone, Serialize, JsonSchema)]
struct Node {
    children: Vec<Node>,
}

#[tokio::test]
async fn a_wrapped_schema_keeps_its_definitions_at_the_root() {
    let schema = listed(returning("t", Json(Vec::<Node>::new()))).await["outputSchema"].clone();

    assert_eq!(
        (
            &schema["properties"]["result"]["items"]["properties"]["children"]["items"],
            &schema["$defs"]["Node"]["properties"]["children"]["items"],
            schema["properties"]["result"].get("$defs")
        ),
        (
            &json!({ "$ref": "#/$defs/Node" }),
            &json!({ "$ref": "#/$defs/Node" }),
            None
        )
    );
}

#[derive(Clone, Debug)]
struct Broken;

impl fmt::Display for Broken {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("the database is down")
    }
}

impl std::error::Error for Broken {}

fn failing(error: fn() -> ToolError) -> Tool {
    Tool::new("t", move |_: Context, _: Empty| async move {
        Err::<String, _>(error())
    })
}

fn unexpected() -> ToolError {
    Broken.into()
}

fn explicit() -> ToolError {
    ToolError::new("city must not be empty")
}

fn question_mark() -> Tool {
    Tool::new("t", |_: Context, _: Empty| async { Err::<u8, _>(Broken) })
}

fn needs_a_pair() -> Tool {
    Tool::new("t", |_: Context, args: Pair| async move { args.a + args.b })
}

#[expect(
    clippy::panic,
    reason = "the test checks that a panic becomes a tool error"
)]
fn boom() -> String {
    panic!("the handler panicked")
}

fn panicking() -> Tool {
    Tool::new("t", |_: Context, _: Empty| async { boom() })
}

/// A handler that panics before it returns its future, which a plain `fn`
/// returning `Ready` can do and an `async` block cannot.
fn panicking_early() -> Tool {
    Tool::new("t", |_: Context, _: Empty| std::future::ready(boom()))
}

const MASKED: &str = "Error calling tool 't'";

#[rstest]
#[case::explicit(false, failing(explicit), "city must not be empty")]
#[case::explicit_masked(true, failing(explicit), "city must not be empty")]
#[case::unexpected(false, failing(unexpected), "the database is down")]
#[case::unexpected_masked(true, failing(unexpected), MASKED)]
#[case::question_mark(false, question_mark(), "the database is down")]
#[case::invalid_arguments(false, needs_a_pair(), r#"invalid arguments: "a" is required"#)]
#[case::panic(false, panicking(), MASKED)]
#[case::panic_before_the_future(false, panicking_early(), MASKED)]
#[tokio::test]
async fn tool_errors_are_error_results(
    #[case] mask: bool,
    #[case] tool: Tool,
    #[case] message: &str,
) {
    let client = connect(&FastMCP::new("s").mask_error_details(mask).tool(tool)).await;

    let error = client.call_tool("t", json!({})).await.unwrap_err();

    assert!(
        matches!(&error, ClientError::Tool(e) if e.tool() == "t" && e.message() == message && e.raw().is_error == Some(true)),
        "{error:?}"
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_argument_the_tool_does_not_take_is_an_error_result() {
    let client = connect(&FastMCP::new("s").tool(needs_a_pair())).await;

    let error = client
        .call_tool("t", json!({ "a": 1, "b": 2, "extra": 3 }))
        .await
        .unwrap_err();

    assert!(
        matches!(&error, ClientError::Tool(e) if e.message() == r#"invalid arguments: "extra" is not in the schema"#),
        "{error:?}"
    );
    client.close().await.unwrap();
}

fn protocol_error() -> ToolError {
    ToolError::protocol(ProtocolError::invalid_params("no"))
}

fn protocol_error_by_question_mark() -> Tool {
    Tool::new("t", |_: Context, _: Empty| async {
        Err::<u8, _>(ProtocolError::invalid_params("no"))?;
        Ok::<_, ToolError>(1)
    })
}

#[rstest]
#[case::protocol_error(failing(protocol_error), "t")]
#[case::question_mark(protocol_error_by_question_mark(), "t")]
#[case::into(failing(|| ProtocolError::invalid_params("no").into()), "t")]
#[case::unknown_tool(add(), "missing")]
#[tokio::test]
async fn protocol_errors_are_json_rpc_errors(#[case] tool: Tool, #[case] name: &str) {
    let client = connect(&FastMCP::new("s").mask_error_details(true).tool(tool)).await;

    let error = client.call_tool(name, json!({})).await.unwrap_err();

    assert!(
        matches!(&error, ClientError::Protocol(e) if e.code() == -32602),
        "{error:?}"
    );
    client.close().await.unwrap();
}

#[derive(Deserialize, JsonSchema)]
#[expect(dead_code, reason = "only the schema is under test")]
struct Tree {
    label: String,
    children: Vec<Tree>,
}

#[tokio::test]
async fn a_recursive_argument_type_keeps_its_ref() {
    let tool = Tool::new("t", |_: Context, _: Tree| async { "ok" });

    let schema = listed(tool).await["inputSchema"].clone();

    assert_eq!(
        (
            &schema["properties"]["children"]["items"],
            schema.get("title"),
            schema.get("$schema")
        ),
        (&json!({ "$ref": "#" }), None, None)
    );
}

#[tokio::test]
async fn a_definition_carries_every_builder_setting() {
    let tool = add()
        .description("Add two numbers.")
        .title("Add")
        .tags(["math"])
        .read_only(true)
        .destructive(false)
        .idempotent(true)
        .open_world(false)
        .meta(json!({ "fastmcp": { "extra": 1 } }))
        .ui("ui://calc/view");

    assert_eq!(
        listed(tool).await,
        json!({
            "name": "add",
            "title": "Add",
            "description": "Add two numbers.",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "a": { "type": "integer", "format": "int64", "description": "The first addend." },
                    "b": { "type": "integer", "format": "int64" }
                },
                "required": ["a", "b"],
                "additionalProperties": false
            },
            "outputSchema": wrapping(&json!({ "type": "integer", "format": "int64" })),
            "annotations": {
                "readOnlyHint": true,
                "destructiveHint": false,
                "idempotentHint": true,
                "openWorldHint": false
            },
            "_meta": {
                "fastmcp": { "tags": ["math"], "extra": 1 },
                "ui": { "resourceUri": "ui://calc/view" }
            }
        })
    );
}

#[tokio::test]
async fn non_object_arguments_keep_their_schema() {
    let tool = Tool::new("t", |_: Context, n: i64| async move { n });

    assert_eq!(
        listed(tool).await["inputSchema"],
        json!({ "type": "integer", "format": "int64" })
    );
}

#[tokio::test]
async fn a_tool_with_the_same_name_replaces_the_first() {
    let mcp = FastMCP::new("s")
        .tool(returning("t", "first"))
        .tool(returning("t", "second"));
    let client = connect(&mcp).await;

    let result = client.call_tool("t", json!({})).await.unwrap();

    assert_eq!(
        (client.list_tools().await.unwrap().len(), result.text()),
        (1, Some("second"))
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn list_tools_follows_every_page() {
    let names = ["a", "b", "c"];
    let mcp = FastMCP::new("s")
        .list_page_size(2)
        .tools(names.map(|n| returning(n, ())));
    let client = connect(&mcp).await;

    let tools = client.list_tools().await.unwrap();

    assert_eq!(
        tools.iter().map(|t| t.name.as_ref()).collect::<Vec<_>>(),
        names
    );
    client.close().await.unwrap();
}

#[derive(Clone, Debug, PartialEq)]
struct Db(&'static str);

#[tokio::test]
async fn state_reaches_the_handler() {
    let tool = Tool::new("t", |ctx: Context, _: Empty| async move {
        let State(db) = fastmcp::__private::state::<Db>(&ctx)?;
        Ok::<_, ToolError>(format!("{} {:?}", db.0, ctx.state::<u8>()))
    })
    .requires_state::<Db>();
    let client = connect(&FastMCP::new("s").state(Db("pg")).tool(tool)).await;

    let result = client.call_tool("t", json!({})).await.unwrap();

    assert_eq!(result.text(), Some("pg None"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn missing_state_is_an_error_at_connect() {
    let tool = add().requires_state::<Db>();

    let error = Client::connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap_err();

    assert_eq!(
        error.to_string(),
        "the connection failed: add needs State<tools::Db>, which was never registered"
    );
}

#[tokio::test]
async fn state_without_a_registration_is_a_tool_error() {
    let tool = Tool::new("t", |ctx: Context, _: Empty| async move {
        fastmcp::__private::state::<Db>(&ctx).map(|_| "")
    });
    let client = connect(&FastMCP::new("s").tool(tool)).await;

    let error = client.call_tool("t", json!({})).await.unwrap_err();

    assert_eq!(error.to_string(), "no State<tools::Db> was registered");
    client.close().await.unwrap();
}

#[tokio::test]
async fn the_context_describes_the_request() {
    let tool = Tool::new("t", |ctx: Context, _: Empty| async move {
        ctx.insert(Arc::new(3_u32));
        let other = ctx.clone();
        let debug = format!("{ctx:?}");
        format!(
            "{:?} {} {:?} {} {}",
            other.get::<Arc<u32>>(),
            ctx.protocol_version(),
            ctx.get::<String>(),
            ctx.is_cancelled(),
            debug.contains(&format!("{:?}", ctx.request_id())),
        )
    });

    let result = call(tool).await;

    assert_eq!(
        result.content,
        vec![ContentBlock::text("Some(3) 2026-07-28 None false true")]
    );
}

#[tokio::test]
async fn blocking_work_runs_off_the_runtime() {
    assert_eq!(
        fastmcp::__private::spawn_blocking(|| 2 + 2).await.unwrap(),
        4
    );
}

#[expect(
    non_camel_case_types,
    reason = "named as #[tool] names the struct it generates"
)]
struct generated {}

impl ToolDef for generated {
    fn tool() -> Tool {
        add()
    }
}

#[tokio::test]
async fn tools_from_definitions_register_by_name() {
    let mcp = FastMCP::new("s")
        .tools(fastmcp::tools![generated])
        .tool(tools::of::<generated>().title("Add"));
    let client = connect(&mcp).await;

    let tools = client.list_tools().await.unwrap();

    assert_eq!(
        tools.iter().map(|t| t.title.as_deref()).collect::<Vec<_>>(),
        [Some("Add")]
    );
    client.close().await.unwrap();
}

#[test]
fn a_tool_debugs_as_its_definition() {
    assert!(format!("{:?}", add()).starts_with("Tool { definition: Tool { name: \"add\""));
}
